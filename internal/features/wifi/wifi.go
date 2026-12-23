// Package wifi manages this host's wireless network through NetworkManager. It
// works before the host is in any cluster.
package wifi

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"nixmox/internal/daemon"
	"nixmox/internal/sysexec"
	"nixmox/internal/wire"
)

type Network = wire.WifiNetwork

type Listing = wire.WifiListing

// ErrUnavailable means this host has no usable wireless setup.
var ErrUnavailable = errors.New("no Wi-Fi interface managed by NetworkManager")

func List(ctx context.Context, d *daemon.Daemon) (Listing, error) {
	out := Listing{HostID: d.HostID, Networks: []Network{}}
	if !sysexec.Exists("nmcli") {
		return out, ErrUnavailable
	}
	devices, err := sysexec.Text(ctx, d.Exec, "nmcli", "--terse", "--fields", "DEVICE,TYPE", "device")
	if err != nil {
		return out, err
	}
	for _, line := range strings.Split(devices, "\n") {
		if f := fields(line); len(f) == 2 && f[1] == "wifi" {
			out.Interface = f[0]
			break
		}
	}
	if out.Interface == "" {
		return out, ErrUnavailable
	}
	text, err := sysexec.Text(ctx, d.Exec, "nmcli", "--terse", "--fields", "IN-USE,SSID,SECURITY,SIGNAL", "device", "wifi", "list", "ifname", out.Interface, "--rescan", "auto")
	if err != nil {
		return out, err
	}
	out.Networks = parse(text)
	return out, nil
}

// parse keeps the strongest access point of each network.
func parse(text string) []Network {
	out := []Network{}
	at := map[string]int{}
	for _, line := range strings.Split(text, "\n") {
		f := fields(line)
		if len(f) != 4 || f[1] == "" {
			continue
		}
		signal, _ := strconv.Atoi(f[3])
		n := Network{SSID: f[1], Security: strings.ToLower(f[2]), SignalPercent: signal, Connected: f[0] == "*"}
		if n.Security == "" {
			n.Security = "open"
		}
		if i, seen := at[n.SSID]; seen {
			out[i].Connected = out[i].Connected || n.Connected
			out[i].SignalPercent = max(out[i].SignalPercent, signal)
			continue
		}
		at[n.SSID] = len(out)
		out = append(out, n)
	}
	return out
}

// fields splits nmcli's terse format, where a backslash escapes the separator.
func fields(line string) []string {
	var out []string
	var cur strings.Builder
	escaped := false
	for _, r := range line {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == ':':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(out, cur.String())
}

// Connect joins a network. The password goes through stdin, so it never appears
// in the process list.
func Connect(ctx context.Context, d *daemon.Daemon, ssid, password string) error {
	if ssid == "" || strings.HasPrefix(ssid, "-") || strings.ContainsAny(password, "\r\n") {
		return errors.New("invalid network name or password")
	}
	if !sysexec.Exists("nmcli") {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	args := []string{"--wait", "45"}
	cmd := sysexec.Cmd{Name: "nmcli"}
	if password != "" {
		args = append(args, "--ask")
		cmd.Stdin = strings.NewReader(password + "\n")
	}
	cmd.Args = append(args, "device", "wifi", "connect", ssid)
	return d.Exec.Run(ctx, cmd)
}
