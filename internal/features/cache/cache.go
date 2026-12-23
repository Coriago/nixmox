// Package cache serves this host's Nix store to the cluster (/store-cache) and
// a gateway that looks in every member's store (/cache).
package cache

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nix-community/go-nix/pkg/narinfo/signature"

	"nixmox/internal/daemon"
	"nixmox/internal/nix"
	"nixmox/internal/records"
	"nixmox/internal/store"
	"nixmox/internal/sysexec"
)

const (
	storeDir      = "/nix/store"
	lookupTimeout = 3 * time.Second
	stallTimeout  = 30 * time.Second
)

type Cache struct {
	d      *daemon.Daemon
	client *http.Client

	mu     sync.Mutex
	seen   time.Time // modification time of the indexed store directory
	index  map[string]string
	signer *signature.SecretKey
	owner  string // cluster the signer belongs to
}

func New(d *daemon.Daemon) *Cache {
	return &Cache{d: d, client: &http.Client{Transport: &http.Transport{
		MaxIdleConnsPerHost: 32, ResponseHeaderTimeout: lookupTimeout, IdleConnTimeout: time.Minute,
	}}}
}

func (c *Cache) Routes(r *gin.Engine) {
	info := func(g *gin.Context) {
		// Upstream caches have priority 40 and are asked first.
		g.String(http.StatusOK, "StoreDir: "+storeDir+"\nWantMassQuery: 1\nPriority: 50\n")
	}
	r.GET("/store-cache/nix-cache-info", info)
	r.GET("/store-cache/:file", c.localInfo)
	r.HEAD("/store-cache/:file", c.localInfo)
	r.GET("/store-cache/nar/:file", c.localNAR)
	r.GET("/cache/nix-cache-info", info)
	r.GET("/cache/:file", c.gatewayInfo)
	r.HEAD("/cache/:file", c.gatewayInfo)
	r.GET("/cache/nar/:node/:file", c.gatewayNAR)
	r.GET("/cache", c.describe)
}

var (
	infoName = regexp.MustCompile(`^([0-9a-df-np-sv-z]{32})\.narinfo$`)
	narName  = regexp.MustCompile(`^([0-9a-df-np-sv-z]{32})-([0-9a-df-np-sv-z]{52})\.nar$`)
	errGone  = errors.New("not in this store")
)

// ---- local store ----

// find maps a hash to its store path. The directory listing is reused until the
// store changes, because one build asks for thousands of paths.
func (c *Cache) find(hash string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, err := os.Stat(storeDir)
	if err != nil {
		return "", err
	}
	if c.index == nil || !st.ModTime().Equal(c.seen) {
		dir, err := os.Open(storeDir)
		if err != nil {
			return "", err
		}
		defer dir.Close()
		names, err := dir.Readdirnames(-1)
		if err != nil {
			return "", err
		}
		c.index = make(map[string]string, len(names))
		for _, n := range names {
			if p := filepath.Join(storeDir, n); nix.ValidStorePath(p) && !strings.HasSuffix(n, ".drv") && !strings.HasSuffix(n, ".lock") {
				c.index[n[:32]] = p
			}
		}
		c.seen = st.ModTime()
	}
	if p, ok := c.index[hash]; ok {
		return p, nil
	}
	return "", errGone
}

func (c *Cache) key(ctx context.Context) (*signature.SecretKey, error) {
	s, err := c.d.Stores()
	if err != nil {
		return nil, err
	}
	cluster := c.d.Local.Get().Cluster
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.signer != nil && cluster != nil && c.owner == cluster.ID {
		return c.signer, nil
	}
	e, err := s.Secrets.Get(ctx, store.KeySecrets)
	if err != nil {
		return nil, err
	}
	k, err := signature.LoadSecretKey(e.Value.CacheSigningKey)
	if err != nil {
		return nil, err
	}
	if cluster != nil {
		c.signer, c.owner = &k, cluster.ID
	}
	return &k, nil
}

type pathInfo struct {
	path, narHash, narSize string
	references             []string
}

func (c *Cache) query(ctx context.Context, path string) (pathInfo, error) {
	i := pathInfo{path: path}
	var err error
	if i.narHash, err = sysexec.Text(ctx, c.d.Exec, "nix-store", "--query", "--hash", path); err != nil {
		return i, errGone // present on disk, but not registered as valid
	}
	if i.narSize, err = sysexec.Text(ctx, c.d.Exec, "nix-store", "--query", "--size", path); err != nil {
		return i, err
	}
	refs, err := sysexec.Text(ctx, c.d.Exec, "nix-store", "--query", "--references", path)
	i.references = strings.Fields(refs)
	slices.Sort(i.references) // signatures cover the sorted list; nix-store lists them in any order
	return i, err
}

func (i pathInfo) narinfo(key *signature.SecretKey) (string, error) {
	fingerprint := strings.Join([]string{"1", i.path, i.narHash, i.narSize, strings.Join(i.references, ",")}, ";")
	sig, err := key.Sign(rand.Reader, fingerprint)
	if err != nil {
		return "", err
	}
	names := make([]string, len(i.references))
	for n, r := range i.references {
		names[n] = filepath.Base(r)
	}
	hash := filepath.Base(i.path)[:32]
	return fmt.Sprintf("StorePath: %s\nURL: nar/%s-%s.nar\nCompression: none\nFileHash: %s\nFileSize: %s\nNarHash: %s\nNarSize: %s\nReferences: %s\nSig: %s\n",
		i.path, hash, strings.TrimPrefix(i.narHash, "sha256:"), i.narHash, i.narSize, i.narHash, i.narSize, strings.Join(names, " "), sig.String()), nil
}

func (c *Cache) localInfo(g *gin.Context) {
	m := infoName.FindStringSubmatch(g.Param("file"))
	if m == nil {
		g.String(http.StatusNotFound, "not found\n")
		return
	}
	text, err := c.lookup(g, m[1])
	switch {
	case errors.Is(err, errGone):
		g.String(http.StatusNotFound, "not found\n")
	case err != nil:
		g.String(http.StatusServiceUnavailable, "%v\n", err)
	default:
		g.Data(http.StatusOK, "text/x-nix-narinfo", []byte(text))
	}
}

func (c *Cache) lookup(ctx context.Context, hash string) (string, error) {
	path, err := c.find(hash)
	if err != nil {
		return "", err
	}
	key, err := c.key(ctx)
	if err != nil {
		return "", err
	}
	i, err := c.query(ctx, path)
	if err != nil {
		return "", err
	}
	return i.narinfo(key)
}

func (c *Cache) localNAR(g *gin.Context) {
	m := narName.FindStringSubmatch(g.Param("file"))
	if m == nil {
		g.String(http.StatusNotFound, "not found\n")
		return
	}
	path, err := c.find(m[1])
	if err == nil {
		var i pathInfo
		if i, err = c.query(g, path); err == nil && strings.TrimPrefix(i.narHash, "sha256:") != m[2] {
			err = errGone
		} else if err == nil {
			g.Header("Content-Length", i.narSize)
		}
	}
	if err != nil {
		g.Header("Content-Length", "")
		g.String(http.StatusNotFound, "not found\n")
		return
	}
	g.Header("Content-Type", "application/x-nix-nar")
	g.Status(http.StatusOK)
	if err := c.d.Exec.Run(g.Request.Context(), sysexec.Cmd{Name: "nix-store", Args: []string{"--dump", path}, Stdout: g.Writer}); err != nil {
		slog.Debug("store dump ended early", "path", path, "error", err)
	}
}

// ---- gateway ----

type peer struct {
	id   string
	urls []string // overlay first
}

func (c *Cache) peers(ctx context.Context) ([]peer, error) {
	s, err := c.d.Stores()
	if err != nil {
		return nil, err
	}
	hosts, err := s.Hosts.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []peer
	for _, h := range store.Values(hosts) {
		if h.NodeID == c.d.HostID || !h.Online(time.Now()) {
			continue
		}
		p := peer{id: h.NodeID}
		for _, e := range h.Endpoints {
			p.urls = append(p.urls, e.HTTP+"/store-cache")
		}
		if len(p.urls) > 0 {
			out = append(out, p)
		}
	}
	return out, nil
}

// get asks one host, trying its other addresses when one does not connect.
func (c *Cache) get(ctx context.Context, p peer, file string) (*http.Response, error) {
	err := errors.New("host has no address")
	for _, u := range p.urls {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, u+"/"+file, nil)
		if rerr != nil {
			return nil, rerr
		}
		var resp *http.Response
		if resp, err = c.client.Do(req); err != nil {
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil, err
}

// gatewayInfo returns the first answer any host has. The answer names its host,
// so the archive is fetched from the same place.
func (c *Cache) gatewayInfo(g *gin.Context) {
	m := infoName.FindStringSubmatch(g.Param("file"))
	if m == nil {
		g.String(http.StatusNotFound, "not found\n")
		return
	}
	reply := func(node, text string) {
		g.Data(http.StatusOK, "text/x-nix-narinfo", []byte(strings.Replace(text, "\nURL: nar/", "\nURL: nar/"+node+"/", 1)))
	}
	if text, err := c.lookup(g, m[1]); err == nil {
		reply(c.d.HostID, text)
		return
	}
	peers, err := c.peers(g)
	if err != nil {
		g.String(http.StatusServiceUnavailable, "%v\n", err)
		return
	}
	ctx, cancel := context.WithTimeout(g.Request.Context(), lookupTimeout)
	defer cancel()
	type answer struct{ node, text string }
	answers := make(chan answer, len(peers))
	for _, p := range peers {
		go func() {
			a := answer{node: p.id}
			if resp, err := c.get(ctx, p, m[1]+".narinfo"); err == nil {
				raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				if err == nil {
					a.text = string(raw)
				}
			}
			answers <- a
		}()
	}
	for range peers {
		if a := <-answers; a.text != "" {
			reply(a.node, a.text)
			return
		}
	}
	g.String(http.StatusNotFound, "not found\n")
}

// gatewayNAR streams an archive. Until the first byte arrives another host can
// take over; the file name contains the content hash, so any copy is the same.
// After that a failure ends the response, never mixing two sources.
func (c *Cache) gatewayNAR(g *gin.Context) {
	file, node := g.Param("file"), g.Param("node")
	if !narName.MatchString(file) {
		g.String(http.StatusNotFound, "not found\n")
		return
	}
	if node == c.d.HostID {
		c.localNAR(g)
		return
	}
	peers, err := c.peers(g)
	if err != nil {
		g.String(http.StatusServiceUnavailable, "%v\n", err)
		return
	}
	for i, p := range peers {
		if p.id == node {
			peers[0], peers[i] = peers[i], peers[0]
		}
	}
	for _, p := range peers {
		ctx, cancel := context.WithCancel(g.Request.Context())
		stall := time.AfterFunc(stallTimeout, cancel)
		done := func() { stall.Stop(); cancel() }
		resp, err := c.get(ctx, p, "nar/"+file)
		if err != nil {
			done()
			continue
		}
		if resp.ContentLength <= 0 { // without a length the client cannot notice a cut
			resp.Body.Close()
			done()
			continue
		}
		first := make([]byte, 64<<10)
		n, err := io.ReadAtLeast(resp.Body, first, 1)
		if err != nil {
			resp.Body.Close()
			done()
			continue
		}
		g.Header("Content-Type", "application/x-nix-nar")
		g.Header("Content-Length", fmt.Sprint(resp.ContentLength))
		g.Status(http.StatusOK)
		_, err = io.Copy(g.Writer, io.MultiReader(bytes.NewReader(first[:n]), watched{resp.Body, stall}))
		resp.Body.Close()
		done()
		if err != nil {
			slog.Warn("cache transfer ended early", "host", p.id, "error", err)
		}
		return
	}
	g.String(http.StatusNotFound, "not found\n")
}

// watched postpones the stall timer whenever data arrives.
type watched struct {
	r     io.Reader
	stall *time.Timer
}

func (w watched) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if n > 0 {
		w.stall.Reset(stallTimeout)
	}
	return n, err
}

func (c *Cache) describe(g *gin.Context) {
	s, err := c.d.Stores()
	if err != nil {
		g.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	id, err := s.Cluster.Get(g, store.KeyIdentity)
	if err != nil {
		g.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		return
	}
	peers, err := c.peers(g)
	if err != nil {
		g.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		return
	}
	info := records.CacheInfo{GatewayURL: "http://" + g.Request.Host + "/cache", PublicKey: id.Value.CachePublicKey,
		Peers: []records.CachePeer{{NodeID: c.d.HostID, StoreURL: "http://" + g.Request.Host + "/store-cache"}}}
	for _, p := range peers {
		info.Peers = append(info.Peers, records.CachePeer{NodeID: p.id, StoreURL: p.urls[0]})
	}
	g.JSON(http.StatusOK, info)
}
