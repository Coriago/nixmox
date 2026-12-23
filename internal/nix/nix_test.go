package nix

import (
	"fmt"
	"strings"
	"testing"

	"nixmox/internal/records"
)

func TestDiff(t *testing.T) {
	p := func(names ...string) (out []string) {
		for _, n := range names {
			out = append(out, "/nix/store/"+strings.Repeat("a", 32)+"-"+n)
		}
		return
	}
	d := Diff(Closure{Paths: p("curl-8.10.0", "curl-8.10.0-bin", "gone-1.0", "unit-script", "tool"), Chosen: p("tool", "curl-8.10.0-bin")},
		Closure{Paths: p("curl-8.11.0", "curl-8.11.0-man", "ripgrep-14.1.1", "other-script", "font-util-1.4.1", "tool", "hello-script"), Chosen: p("tool", "hello-script")})
	want := "{[{font-util 1.4.1} {hello-script } {ripgrep 14.1.1}] [{gone 1.0}] [{curl 8.10.0 8.11.0}]}"
	if got := fmt.Sprint(d); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestLogParser(t *testing.T) {
	var log strings.Builder
	var last *records.BuildProgress
	p := NewLogParser(&log, func(b *records.BuildProgress) { last = b })
	fmt.Fprint(p, `@nix {"action":"start","id":1,"type":104,"text":""}
@nix {"action":"start","id":2,"type":103,"text":""}
@nix {"action":"start","id":3,"type":105,"text":"building foo","fields":["/nix/store/00000000000000000000000000000000-foo-1.drv"]}
@nix {"action":"start","id":4,"type":101,"text":"","fields":["https://x"]}
@nix {"action":"result","id":4,"type":105,"fields":[500,1000,0,0]}
@nix {"action":"stop","id":4}
@nix {"action":"result","id":1,"type":105,"fields":[1,3,1,0]}
@nix {"action":"result","id":2,"type":105,"fields":[4,5,1,0]}
@nix {"action":"result","id":3,"type":101,"fields":["compiling"]}
@nix {"action":"msg","level":0,"msg":"\u001b[31merror:\u001b[0m bad"}
plain`)
	p.Close()
	if last.BuildsCompleted != 1 || last.BuildsTotal != 3 || last.DownloadsCompleted != 4 || last.DownloadedBytes != 500 || len(last.Active) != 1 {
		t.Fatalf("%+v", last)
	}
	if p.Errors() != "error: bad" || !strings.Contains(log.String(), "foo-1> compiling") || !strings.HasSuffix(log.String(), "plain\n") {
		t.Fatalf("%q %q", p.Errors(), log.String())
	}
}
