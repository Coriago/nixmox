// Package power reboots and stops hosts, and restarts their daemon, without
// surprising the cluster.
package power

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"nixmox/internal/ctl"
	"nixmox/internal/daemon"
	"nixmox/internal/features/cluster"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/sysexec"
	"nixmox/internal/tasks"
)

// Unit is the systemd service of the daemon.
const Unit = "nixmox.service"

// transitionTimeout is how long a host may take to go down after the command.
const transitionTimeout = 5 * time.Minute

func Handlers() []tasks.Handler {
	return []tasks.Handler{
		{Type: records.TaskReboot, Persist: true, Run: reboot},
		{Type: records.TaskShutdown, Persist: true, Run: shutdown},
		{Type: records.TaskDaemonRestart, Persist: true, Run: restartDaemon},
	}
}

// Components undoes a drain that a power transition left behind.
func Components(g *tasks.Registry) []daemon.Component {
	return []daemon.Component{{Name: "power/restore", When: daemon.Joined, Run: func(ctx context.Context, d *daemon.Daemon) error {
		return ctl.Run(ctx, "power/restore", 30*time.Second, func(ctx context.Context, _ string) error {
			m, err := d.S().Members.Get(ctx, d.HostID)
			if err != nil || d.Stopping() || m.Value.Servers.Primary != records.ServerDrain || m.Value.Transition != records.Settled {
				return nil
			}
			active, err := d.S().Tasks.List(ctx)
			if err != nil {
				return err
			}
			for _, t := range store.Values(active) {
				switch t.Type {
				case records.TaskEvacuation, records.TaskRestore, records.TaskPromotion, records.TaskDemotion, records.TaskRemoval:
					if !t.Status.Done() {
						return errBusy
					}
				case records.TaskReboot, records.TaskShutdown, records.TaskDaemonRestart, records.TaskLaunch:
					if !t.Status.Done() && t.HostID == d.HostID {
						return errBusy
					}
				}
			}
			slog.Info("this host is back; it can hold replicas again")
			t := records.NewTask(records.ClusterOwner, records.TaskRestore, records.MembershipInput{NodeID: d.HostID})
			_, err = g.Submit(ctx, d.S(), t)
			return err
		}, ctl.Watch(d.S().Members, d.HostID, ctl.ToKey("self")), ctl.Resync(time.Minute))
	}}}
}

var errBusy = errors.New("waiting for running membership and power tasks")

type before struct {
	BootID    string    `json:"bootId"`
	StartedAt time.Time `json:"startedAt"`
}

// Leave prepares the cluster for this host going away and marks it as stopping.
// The returned function takes the mark back if the host stays after all.
func Leave(ctx context.Context, r *tasks.Run, in records.PowerInput) (stay func(), err error) {
	d := r.D()
	stay = func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		cluster.SetPhase(cctx, d, false)
	}
	if !in.Force {
		child := records.MembershipInput{NodeID: d.HostID, Evacuate: in.Evacuate}
		if err := r.RunChild(ctx, records.ClusterOwner, "evacuation", records.TaskEvacuation, child, nil); err != nil {
			return stay, err
		}
	}
	cluster.SetPhase(ctx, d, true)
	return stay, nil
}

// Schedule runs a command shortly after now, outside this service, so the task
// state is safe before the host changes.
func Schedule(ctx context.Context, d *daemon.Daemon, delay time.Duration, command ...string) error {
	args := append([]string{"--collect", fmt.Sprintf("--on-active=%d", int(delay.Seconds())), "--timer-property=AccuracySec=100ms"}, command...)
	_, err := sysexec.Output(ctx, d.Exec, "systemd-run", args...)
	return err
}

// AwaitTransition blocks until the daemon stops. Returning at all means the
// transition did not happen.
func AwaitTransition(ctx context.Context, what string) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(transitionTimeout):
		return fmt.Errorf("the %s did not happen within %s", what, transitionTimeout)
	}
}

func transition(ctx context.Context, r *tasks.Run, what string, happened func(before) bool, command ...string) error {
	in, err := tasks.Input[records.PowerInput](r)
	if err != nil {
		return err
	}
	var prev before
	if r.Load("previous", &prev) {
		if !happened(prev) {
			return fmt.Errorf("the daemon came back without the %s", what)
		}
		return nil
	}
	stay, err := Leave(ctx, r, in)
	if err == nil {
		err = errors.Join(r.Checkpoint(ctx, "previous", before{r.D().BootID, r.D().StartedAt}), r.ExpectRestart())
	}
	if err == nil {
		r.Log.Info("scheduling " + what)
		err = Schedule(ctx, r.D(), 2*time.Second, command...)
	}
	if err == nil {
		err = AwaitTransition(ctx, what)
	}
	if Staying(ctx) {
		stay()
	}
	return err
}

// Staying is false while the daemon itself is stopping, which is what a
// transition waits for. An operator's cancellation keeps the host here.
func Staying(ctx context.Context) bool {
	return ctx.Err() == nil || errors.Is(context.Cause(ctx), tasks.ErrCancelled)
}

func reboot(ctx context.Context, r *tasks.Run) (any, error) {
	d := r.D()
	err := transition(ctx, r, "reboot", func(b before) bool { return b.BootID != d.BootID }, "systemctl", "reboot")
	return records.RebootResult{BootID: d.BootID, ValidatedAt: time.Now().UTC()}, err
}

func restartDaemon(ctx context.Context, r *tasks.Run) (any, error) {
	d := r.D()
	err := transition(ctx, r, "daemon restart", func(b before) bool { return !b.StartedAt.Equal(d.StartedAt) }, "systemctl", "restart", Unit)
	return records.RestartResult{StartedAt: d.StartedAt, Version: daemon.Version}, err
}

// shutdown is complete once the command is accepted.
func shutdown(ctx context.Context, r *tasks.Run) (any, error) {
	in, err := tasks.Input[records.PowerInput](r)
	if err != nil {
		return nil, err
	}
	if r.Load("previous", new(before)) {
		return nil, nil // it went down before the outcome was stored
	}
	stay, err := Leave(ctx, r, in)
	if err == nil {
		err = r.Checkpoint(ctx, "previous", before{r.D().BootID, r.D().StartedAt})
	}
	if err == nil {
		err = Schedule(ctx, r.D(), 5*time.Second, "systemctl", "poweroff")
	}
	if err != nil {
		stay()
	}
	return nil, err
}
