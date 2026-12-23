package terminal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nixmox/internal/client"
	"nixmox/internal/records"
	"nixmox/internal/ui/console"
	"nixmox/internal/ui/kit/term"
	"nixmox/internal/wire"
)

func TestKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(wire.Health{Name: "cedar", Status: "online",
			Endpoints: []records.Endpoint{{Interface: "eth0", HTTP: "http://192.0.2.1:8080"}}})
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer srv.Close()
	defer cancel()
	s := &screen{width: 80, height: 24, focus: -1}
	s.c = console.New(ctx, client.New(srv.URL), func() {})
	for end := time.Now().Add(5 * time.Second); !strings.Contains(s.content, "Create a cluster"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no setup page:\n" + s.content)
		}
		s.draw()
	}
	press := func(k tea.Key) { s.Update(tea.KeyPressMsg(k)) }
	press(tea.Key{Code: tea.KeyDown})
	for _, r := range "q1" { // shortcuts are text inside a text field
		press(tea.Key{Code: r, Text: string(r)})
	}
	if !strings.Contains(ansi.Strip(s.content), "Address of a member: q1") {
		t.Fatal("text was not entered:\n" + ansi.Strip(s.content))
	}
	press(tea.Key{Code: tea.KeyBackspace})
	if strings.Contains(ansi.Strip(s.content), "q1") {
		t.Fatal("backspace did nothing")
	}
	press(tea.Key{Code: tea.KeyTab})
	press(tea.Key{Code: '2', Text: "2"})
	if s.c.Route() != "network" {
		t.Fatalf("2 opened %q", s.c.Route())
	}
	for _, l := range strings.Split(s.content, "\n") {
		if ansi.StringWidth(l) > 80 {
			t.Fatalf("line is too wide: %q", l)
		}
	}
	if strings.Contains(s.content, term.Mark) {
		t.Fatal("the focus mark is visible")
	}
}
