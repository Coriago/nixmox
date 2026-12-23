// Package telemetry samples host metrics through the OpenTelemetry SDK and
// publishes OTLP JSON over NATS. Only the latest sample matters.
package telemetry

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	psnet "github.com/shirou/gopsutil/v4/net"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"

	"nixmox/internal/daemon"
	"nixmox/internal/loop"
	"nixmox/internal/safe"
)

const (
	fastEvery = 2 * time.Second
	slowEvery = time.Minute
)

func FastSubject(host string) string { return "telemetry." + host + ".fast" }
func SlowSubject(host string) string { return "telemetry." + host + ".slow" }

// PokeSubject asks a host to publish its slow metrics now, for a new viewer.
func PokeSubject(host string) string { return "telemetry." + host + ".poke" }

func Components() []daemon.Component {
	return []daemon.Component{{Name: "telemetry", When: daemon.Joined, Run: run}}
}

func run(ctx context.Context, d *daemon.Daemon) error {
	nc := d.Link().NC
	res := resource.NewSchemaless(attribute.String("host.id", d.HostID), attribute.String("host.name", d.Local.Get().Name))
	fast, err := newSampler(res, func(m metric.Meter) error { return registerFast(m, d) })
	if err != nil {
		return err
	}
	slow, err := newSampler(res, registerSlow)
	if err != nil {
		return err
	}
	publish := func(s *sampler, subject string) func(context.Context) error {
		return func(ctx context.Context) error {
			raw, err := s.collect(ctx)
			if err != nil {
				return err
			}
			return nc.Publish(subject, raw)
		}
	}
	poked := make(chan *nats.Msg, 1)
	sub, err := nc.ChanSubscribe(PokeSubject(d.HostID), poked)
	if err != nil {
		return err
	}
	defer sub.Unsubscribe()
	g, ctx := safe.WithContext(ctx)
	g.Go(func() error { return loop.Every(ctx, fastEvery, publish(fast, FastSubject(d.HostID))) })
	g.Go(func() error { return loop.Every(ctx, slowEvery, publish(slow, SlowSubject(d.HostID))) })
	g.Go(func() error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-poked:
				if err := publish(slow, SlowSubject(d.HostID))(ctx); err != nil {
					return err
				}
			}
		}
	})
	return g.Wait()
}

type sampler struct {
	mu     sync.Mutex
	reader *sdkmetric.ManualReader
}

func newSampler(res *resource.Resource, register func(metric.Meter) error) (*sampler, error) {
	r := sdkmetric.NewManualReader()
	p := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r), sdkmetric.WithResource(res))
	return &sampler{reader: r}, register(p.Meter("nixmox.host"))
}

func (s *sampler) collect(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rm metricdata.ResourceMetrics
	if err := s.reader.Collect(ctx, &rm); err != nil {
		return nil, err
	}
	return encode(rm)
}

// Register adds the fast host metrics to another meter, for OTLP export.
func Register(m metric.Meter) error { return registerFast(m, nil) }

func registerFast(m metric.Meter, d *daemon.Daemon) error {
	var err error
	gauge := func(name, unit string) metric.Float64ObservableGauge {
		g, e := m.Float64ObservableGauge(name, metric.WithUnit(unit))
		if e != nil {
			err = e
		}
		return g
	}
	counter := func(name, unit string) metric.Int64ObservableCounter {
		c, e := m.Int64ObservableCounter(name, metric.WithUnit(unit))
		if e != nil {
			err = e
		}
		return c
	}
	cpuUse := gauge("system.cpu.utilization", "1")
	memUse := gauge("system.memory.usage", "By")
	diskIO, diskOps := counter("system.disk.io", "By"), counter("system.disk.operations", "{operation}")
	netIO := counter("system.network.io", "By")
	latency := gauge("nixmox.network.latency", "ms")
	if err != nil {
		return err
	}
	attr := func(kv ...string) metric.MeasurementOption {
		var a []attribute.KeyValue
		for i := 0; i < len(kv); i += 2 {
			a = append(a, attribute.String(kv[i], kv[i+1]))
		}
		return metric.WithAttributes(a...)
	}
	_, err = m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		if p, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(p) > 0 {
			o.ObserveFloat64(cpuUse, p[0]/100)
		}
		if v, err := mem.VirtualMemoryWithContext(ctx); err == nil {
			o.ObserveFloat64(memUse, float64(v.Used), attr("system.memory.state", "used"))
			o.ObserveFloat64(memUse, float64(v.Available), attr("system.memory.state", "available"))
		}
		if io, err := disk.IOCountersWithContext(ctx); err == nil {
			for name, c := range io {
				if skipDisk(name) {
					continue
				}
				o.ObserveInt64(diskIO, int64(c.ReadBytes), attr("device", name, "disk.io.direction", "read"))
				o.ObserveInt64(diskIO, int64(c.WriteBytes), attr("device", name, "disk.io.direction", "write"))
				o.ObserveInt64(diskOps, int64(c.ReadCount), attr("device", name, "disk.io.direction", "read"))
				o.ObserveInt64(diskOps, int64(c.WriteCount), attr("device", name, "disk.io.direction", "write"))
			}
		}
		if io, err := psnet.IOCountersWithContext(ctx, true); err == nil {
			for _, c := range io {
				if c.Name == "lo" {
					continue
				}
				o.ObserveInt64(netIO, int64(c.BytesRecv), attr("network.interface.name", c.Name, "network.io.direction", "receive"))
				o.ObserveInt64(netIO, int64(c.BytesSent), attr("network.interface.name", c.Name, "network.io.direction", "transmit"))
			}
		}
		if d != nil {
			if l := d.Link(); l != nil {
				if rtt, err := l.NC.RTT(); err == nil {
					o.ObserveFloat64(latency, float64(rtt.Microseconds())/1000, attr("server", l.NC.ConnectedServerName()))
				}
			}
		}
		return nil
	}, cpuUse, memUse, diskIO, diskOps, netIO, latency)
	return err
}

func skipDisk(name string) bool {
	for _, p := range []string{"loop", "ram", "zram", "sr", "dm-"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// registerSlow reports inventory as attributes on slowly changing gauges.
func registerSlow(m metric.Meter) error {
	size, err := m.Int64ObservableGauge("system.filesystem.limit", metric.WithUnit("By"))
	if err != nil {
		return err
	}
	free, err := m.Int64ObservableGauge("system.filesystem.free", metric.WithUnit("By"))
	if err != nil {
		return err
	}
	cores, err := m.Int64ObservableGauge("system.cpu.logical.count", metric.WithUnit("{cpu}"))
	if err != nil {
		return err
	}
	memory, err := m.Int64ObservableGauge("system.memory.limit", metric.WithUnit("By"))
	if err != nil {
		return err
	}
	iface, err := m.Int64ObservableGauge("nixmox.network.interface", metric.WithUnit("1"))
	if err != nil {
		return err
	}
	uptime, err := m.Int64ObservableGauge("system.uptime", metric.WithUnit("s"))
	if err != nil {
		return err
	}
	memType, memSpeed := memoryModule()
	_, err = m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		if parts, err := disk.PartitionsWithContext(ctx, false); err == nil {
			seen := map[string]bool{}
			for _, p := range parts {
				if seen[p.Device] {
					continue // bind mounts repeat the device
				}
				seen[p.Device] = true
				u, err := disk.UsageWithContext(ctx, p.Mountpoint)
				if err != nil {
					continue
				}
				a := metric.WithAttributes(attribute.String("device", p.Device), attribute.String("mountpoint", p.Mountpoint), attribute.String("type", p.Fstype))
				o.ObserveInt64(size, int64(u.Total), a)
				o.ObserveInt64(free, int64(u.Free), a)
			}
		}
		if infos, err := cpu.InfoWithContext(ctx); err == nil && len(infos) > 0 {
			n, _ := cpu.CountsWithContext(ctx, true)
			arch, _ := host.KernelArch()
			o.ObserveInt64(cores, int64(n), metric.WithAttributes(attribute.String("cpu.model.name", infos[0].ModelName), attribute.String("host.arch", arch), attribute.Float64("cpu.mhz", infos[0].Mhz)))
		}
		if v, err := mem.VirtualMemoryWithContext(ctx); err == nil {
			o.ObserveInt64(memory, int64(v.Total), metric.WithAttributes(attribute.String("memory.type", memType), attribute.String("memory.speed", memSpeed)))
		}
		if up, err := host.UptimeWithContext(ctx); err == nil {
			o.ObserveInt64(uptime, int64(up))
		}
		if list, err := psnet.InterfacesWithContext(ctx); err == nil {
			for _, i := range list {
				var addrs []string
				for _, a := range i.Addrs {
					addrs = append(addrs, a.Addr)
				}
				up := int64(0)
				for _, f := range i.Flags {
					if f == "up" {
						up = 1
					}
				}
				o.ObserveInt64(iface, up, metric.WithAttributes(attribute.String("name", i.Name), attribute.String("mac", i.HardwareAddr), attribute.StringSlice("addresses", addrs), attribute.Int("mtu", i.MTU)))
			}
		}
		return nil
	}, size, free, cores, memory, iface, uptime)
	return err
}
