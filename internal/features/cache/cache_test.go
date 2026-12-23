package cache

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"github.com/nix-community/go-nix/pkg/narinfo"
	"github.com/nix-community/go-nix/pkg/narinfo/signature"

	"nixmox/internal/daemon"
	"nixmox/internal/sysexec"
)

type fakeStore map[string]string

func (f fakeStore) Run(_ context.Context, c sysexec.Cmd) error {
	_, err := fmt.Fprintln(c.Stdout, f[c.Args[1]])
	return err
}

// Nix computes the signed text from sorted references, whatever the file says.
func TestSignature(t *testing.T) {
	path := func(c, name string) string { return "/nix/store/" + strings.Repeat(c, 32) + "-" + name }
	self, first, last := path("c", "self-1"), path("a", "first-1"), path("z", "last-1")
	c := New(&daemon.Daemon{Exec: fakeStore{
		"--hash": "sha256:" + strings.Repeat("0", 52), "--size": "1234", "--references": last + "\n" + first + "\n" + self,
	}})
	i, err := c.query(t.Context(), self)
	if err != nil {
		t.Fatal(err)
	}
	secret, public, err := signature.GenerateKeypair("test-1", rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	text, err := i.narinfo(&secret)
	if err != nil {
		t.Fatal(err)
	}
	info, err := narinfo.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	want := fmt.Sprintf("1;%s;sha256:%s;1234;%s,%s,%s", self, strings.Repeat("0", 52), first, self, last)
	if !public.Verify(want, info.Signatures[0]) {
		t.Errorf("the signature does not cover %s", want)
	}
}
