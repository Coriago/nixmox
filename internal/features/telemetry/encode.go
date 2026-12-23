package telemetry

import (
	"fmt"
	"os"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	pb "go.opentelemetry.io/proto/otlp/metrics/v1"
	respb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// encode converts SDK metrics to OTLP JSON. The SDK keeps its own converter internal.
func encode(rm metricdata.ResourceMetrics) ([]byte, error) {
	out := &pb.ResourceMetrics{Resource: &respb.Resource{Attributes: attributes(rm.Resource.Set())}}
	for _, sm := range rm.ScopeMetrics {
		scope := &pb.ScopeMetrics{Scope: &common.InstrumentationScope{Name: sm.Scope.Name}}
		for _, m := range sm.Metrics {
			p := &pb.Metric{Name: m.Name, Unit: m.Unit}
			switch data := m.Data.(type) {
			case metricdata.Gauge[int64]:
				p.Data = &pb.Metric_Gauge{Gauge: &pb.Gauge{DataPoints: points(data.DataPoints)}}
			case metricdata.Gauge[float64]:
				p.Data = &pb.Metric_Gauge{Gauge: &pb.Gauge{DataPoints: points(data.DataPoints)}}
			case metricdata.Sum[int64]:
				p.Data = &pb.Metric_Sum{Sum: &pb.Sum{DataPoints: points(data.DataPoints), IsMonotonic: data.IsMonotonic, AggregationTemporality: pb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE}}
			default:
				return nil, fmt.Errorf("metric %s has unsupported type %T", m.Name, data)
			}
			scope.Metrics = append(scope.Metrics, p)
		}
		out.ScopeMetrics = append(out.ScopeMetrics, scope)
	}
	return protojson.Marshal(&pb.MetricsData{ResourceMetrics: []*pb.ResourceMetrics{out}})
}

func points[N int64 | float64](in []metricdata.DataPoint[N]) []*pb.NumberDataPoint {
	out := make([]*pb.NumberDataPoint, 0, len(in))
	for _, p := range in {
		n := &pb.NumberDataPoint{Attributes: attributes(&p.Attributes), TimeUnixNano: uint64(p.Time.UnixNano())}
		if !p.StartTime.IsZero() {
			n.StartTimeUnixNano = uint64(p.StartTime.UnixNano())
		}
		switch v := any(p.Value).(type) {
		case int64:
			n.Value = &pb.NumberDataPoint_AsInt{AsInt: v}
		case float64:
			n.Value = &pb.NumberDataPoint_AsDouble{AsDouble: v}
		}
		out = append(out, n)
	}
	return out
}

func attributes(set *attribute.Set) []*common.KeyValue {
	var out []*common.KeyValue
	for _, kv := range set.ToSlice() {
		out = append(out, &common.KeyValue{Key: string(kv.Key), Value: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: kv.Value.Emit()}}})
	}
	return out
}

// memoryModule reads the first populated SMBIOS type 17 entry, if readable.
func memoryModule() (kind, speed string) {
	names := map[byte]string{0x18: "DDR3", 0x1a: "DDR4", 0x1b: "LPDDR", 0x1c: "LPDDR2", 0x1d: "LPDDR3", 0x1e: "LPDDR4", 0x22: "DDR5", 0x23: "LPDDR5"}
	entries, _ := os.ReadDir("/sys/firmware/dmi/entries")
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "17-") {
			continue
		}
		raw, err := os.ReadFile("/sys/firmware/dmi/entries/" + e.Name() + "/raw")
		if err != nil || len(raw) < 0x17 || raw[0x0c] == 0 && raw[0x0d] == 0 {
			continue
		}
		return names[raw[0x12]], fmt.Sprintf("%d MT/s", int(raw[0x15])|int(raw[0x16])<<8)
	}
	return "", ""
}
