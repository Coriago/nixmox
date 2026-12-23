// Package records holds every shared data structure in nixmox.
//
// The model is built from a few repeated patterns:
//
//   - Intent and observation are separate records. Member (intent, written by the
//     leader) pairs with Host (observed, written by that host); Repo pairs with
//     RepoStatus. An observation names the revision of the intent it answers.
//   - Definitions that others pin (Recipe, Configuration) are immutable versions,
//     referenced everywhere by VersionRef.
//   - Git content is always referenced by RepoPin.
//   - Work is always a Task, whatever the operation.
package records

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// NewID returns a short random identifier safe for NATS keys, URLs and hostnames.
func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// VersionRef pins an immutable version of a recipe or configuration.
type VersionRef struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// RepoPin references exact content of a tracked repository.
type RepoPin struct {
	ID      string `json:"id"`
	Ref     string `json:"ref,omitempty"`
	SHA     string `json:"sha"`
	RootDir string `json:"rootDir,omitempty"`
	Path    string `json:"path,omitempty"`
}

// ---- cluster and membership ----

type Cluster struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	CreatedByNodeID string    `json:"createdByNodeId"`
	CreatedAt       time.Time `json:"createdAt"`
	CachePublicKey  string    `json:"cachePublicKey"`
}

// ClusterSecrets is never returned by the API. Encryption is deferred (docs/future.md).
type ClusterSecrets struct {
	CacheSigningKey string `json:"cacheSigningKey"`
}

// ClusterSeed lets a configured node enroll without approval.
type ClusterSeed struct {
	Token     string    `json:"token"`
	CreatedAt time.Time `json:"createdAt"`
}

type MemberStatus string

const (
	Unjoined     MemberStatus = "unjoined"
	StatusMember MemberStatus = "member"
	Stable       MemberStatus = "member-stable"
)

type Transition string

const (
	Settled   Transition = ""
	Promoting Transition = "promoting"
	Demoting  Transition = "demoting"
	Removing  Transition = "removing"
)

// ServerIntent is the desired lifecycle of one embedded NATS server.
type ServerIntent string

const (
	ServerStopped ServerIntent = ""      // stopped, storage wiped
	ServerRun     ServerIntent = "run"   // running and holding replicas
	ServerDrain   ServerIntent = "drain" // running, but replicas move away
)

func (i ServerIntent) Running() bool { return i == ServerRun || i == ServerDrain }

// ServerKind names the two servers a host can run.
type ServerKind string

const (
	Primary   ServerKind = "primary"
	Bootstrap ServerKind = "bootstrap"
)

var ServerKinds = []ServerKind{Primary, Bootstrap}

type ServerIntents struct {
	Primary   ServerIntent `json:"primary,omitempty"`
	Bootstrap ServerIntent `json:"bootstrap,omitempty"`
}

func (s ServerIntents) Get(k ServerKind) ServerIntent {
	if k == Bootstrap {
		return s.Bootstrap
	}
	return s.Primary
}

func (s *ServerIntents) Set(k ServerKind, i ServerIntent) {
	if k == Bootstrap {
		s.Bootstrap = i
	} else {
		s.Primary = i
	}
}

// Member is the desired state of one host in the cluster. Writer: leader,
// except for the configuration (API) and the name (that host).
type Member struct {
	NodeID        string        `json:"nodeId"`
	Name          string        `json:"name"`
	ClusterID     string        `json:"clusterId"`
	Status        MemberStatus  `json:"status"`
	Transition    Transition    `json:"transition,omitempty"`
	Servers       ServerIntents `json:"servers"`
	Configuration *VersionRef   `json:"configuration,omitempty"`
	JoinedAt      time.Time     `json:"joinedAt"`
}

func (m Member) IsStable() bool       { return m.Status == Stable }
func (m Member) BootstrapOwner() bool { return m.Servers.Bootstrap.Running() }

type Environment string

const (
	Installed Environment = "installed"
	Installer Environment = "installer"
)

type Endpoint struct {
	Network    string `json:"network"` // lan or overlay
	Interface  string `json:"interface"`
	Address    string `json:"address"`
	HTTP       string `json:"http"`
	NATSClient string `json:"natsClient,omitempty"` // only while a primary server runs
	NATSRoute  string `json:"natsRoute,omitempty"`
}

type DaemonInfo struct {
	Version          string    `json:"version"`
	StartedAt        time.Time `json:"startedAt"`
	UpdateReady      bool      `json:"updateReady"`
	AvailableVersion string    `json:"availableVersion,omitempty"`
}

type ServerState string

const (
	StateStopped  ServerState = "stopped"
	StateStarting ServerState = "starting"
	StateHealthy  ServerState = "healthy"
	StateFailed   ServerState = "failed"
)

// ServerStatus is the observed state of one server and the Member revision it answers.
type ServerStatus struct {
	State       ServerState `json:"state"`
	Name        string      `json:"name,omitempty"`
	ForRevision uint64      `json:"forRevision"`
	Error       string      `json:"error,omitempty"`
}

type ServerStatuses struct {
	Primary   ServerStatus `json:"primary"`
	Bootstrap ServerStatus `json:"bootstrap"`
}

func (s *ServerStatuses) Of(k ServerKind) *ServerStatus {
	if k == Bootstrap {
		return &s.Bootstrap
	}
	return &s.Primary
}

type ComponentHealth struct {
	State     string `json:"state"` // running, restarting
	Restarts  int    `json:"restarts,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

type HostPhase string

const (
	PhaseOnline     HostPhase = "online"
	PhaseStopping   HostPhase = "stopping" // reboot, shutdown or daemon restart in progress
	PhaseOffline    HostPhase = "offline"  // derived by readers from SeenAt, never stored
	HostStaleAfter            = 35 * time.Second
	HostReportEvery           = 10 * time.Second
)

// Host is the observed state of one host. Writer: that host.
type Host struct {
	NodeID      string                     `json:"nodeId"`
	Name        string                     `json:"name"`
	Environment Environment                `json:"environment"`
	System      string                     `json:"system"`
	BootID      string                     `json:"bootId"`
	Phase       HostPhase                  `json:"phase"`
	Endpoints   []Endpoint                 `json:"endpoints"`
	Daemon      DaemonInfo                 `json:"daemon"`
	Servers     ServerStatuses             `json:"servers"`
	Components  map[string]ComponentHealth `json:"components,omitempty"`
	SeenAt      time.Time                  `json:"seenAt"`
}

func (h Host) Online(now time.Time) bool {
	return h.Phase == PhaseOnline && now.Sub(h.SeenAt) < HostStaleAfter
}

// Peer is what a host must remember about another host to reach it after a restart.
type Peer struct {
	NodeID    string     `json:"nodeId"`
	Name      string     `json:"name"`
	Stable    bool       `json:"stable"`
	Servers   []string   `json:"servers,omitempty"` // NATS server names, for recovery without quorum
	Endpoints []Endpoint `json:"endpoints"`
}

// Removal records a force-removed node until an operator clears it.
type Removal struct {
	ClusterID string    `json:"clusterId"`
	NodeID    string    `json:"nodeId"`
	Name      string    `json:"name,omitempty"`
	Removed   bool      `json:"removed"`
	RemovedAt time.Time `json:"removedAt"`
}

// ---- discovery and enrollment ----

type Advertisement struct {
	NodeID    string   `json:"nodeId"`
	ClusterID string   `json:"clusterId,omitempty"`
	Name      string   `json:"name"`
	Endpoints []string `json:"endpoints"`
}

type Discovery struct {
	ID               string        `json:"id"`
	ObservedByHostID string        `json:"observedByHostId"`
	LastSeenAt       time.Time     `json:"lastSeenAt"`
	Advertisement    Advertisement `json:"advertisement"`
}

type EnrollmentStatus string

const (
	EnrollmentPending   EnrollmentStatus = "pending"
	EnrollmentCompleted EnrollmentStatus = "completed"
	EnrollmentRejected  EnrollmentStatus = "rejected"
	EnrollmentFailed    EnrollmentStatus = "failed"
)

type JoiningNode struct {
	NodeID      string `json:"nodeId,omitempty"`
	Name        string `json:"name,omitempty"`
	Endpoint    string `json:"endpoint"`
	DiscoveryID string `json:"discoveryId,omitempty"`
}

type Contact struct {
	NodeID   string `json:"nodeId"`
	Endpoint string `json:"endpoint"`
}

type EnrollmentCluster struct {
	ID          string  `json:"id"`
	Name        string  `json:"name,omitempty"`
	ContactNode Contact `json:"contactNode"`
	Peers       []Peer  `json:"peers,omitempty"` // NATS and HTTP endpoints of stable members
}

type Decision struct {
	Result    string    `json:"result"` // approved or rejected
	ByNodeID  string    `json:"byNodeId"`
	DecidedAt time.Time `json:"decidedAt"`
}

// Enrollment advances only forward through CAS: the API creates and decides it,
// the contact host learns the identity and completes it.
type Enrollment struct {
	ID          string            `json:"id"`
	Status      EnrollmentStatus  `json:"status"`
	CreatedAt   time.Time         `json:"createdAt"`
	JoiningNode JoiningNode       `json:"joiningNode"`
	Cluster     EnrollmentCluster `json:"cluster"`
	Initiator   string            `json:"initiator"`
	Decision    *Decision         `json:"decision"`
	Error       string            `json:"error,omitempty"`
}

func (e Enrollment) Approved() bool { return e.Decision != nil && e.Decision.Result == "approved" }

// ---- repositories ----

type Repo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Ref     string `json:"ref"`
	RootDir string `json:"rootDir"`
	// Dependency repositories were added because a recipe observes them. They are
	// not searched for recipes or configurations.
	Dependency bool      `json:"dependency,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	RefreshAt  time.Time `json:"refreshAt,omitzero"` // bumped to request an immediate fetch
}

type RepoStatus struct {
	ID          string    `json:"id"`
	SHA         string    `json:"sha,omitempty"`
	FetchedAt   time.Time `json:"fetchedAt,omitzero"`
	Error       string    `json:"error,omitempty"`
	ForRevision uint64    `json:"forRevision"`
}

// ---- installers ----

type InstallerRequirements struct {
	Systems  []string `json:"systems"`
	Boards   []string `json:"boards,omitempty"`
	Firmware string   `json:"firmware,omitempty"` // efi, bios, uboot or empty for any
}

type InstallerBuild struct {
	TargetRepo  RepoPin `json:"targetRepo"`
	FlakeDir    string  `json:"flakeDir,omitempty"`
	Installable string  `json:"installable"`     // boot tree: kernel, initrd, cmdline and optional firmware files
	Image       string  `json:"image,omitempty"` // bootable disk image, for boot media
}

type InstallerDef struct {
	ID           string                `json:"id"`
	Source       *RepoPin              `json:"source,omitempty"` // set when declared in a tracked repository
	Name         string                `json:"name"`
	Requirements InstallerRequirements `json:"requirements"`
	Build        InstallerBuild        `json:"build"`
	Preference   int                   `json:"preference,omitempty"`
}

// Method describes an install-prepare or install-finalize implementation.
type Method struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Method string `json:"method"`
}

// Check is the result of a compatibility check for an installer or method.
type Check struct {
	ID         string `json:"id"`
	Compatible bool   `json:"compatible"`
	Preference int    `json:"preference"`
	Reason     string `json:"reason,omitempty"`
}

// ---- live data ----

type LogEntry struct {
	Seq     uint64         `json:"seq,omitempty"`
	Time    time.Time      `json:"time"`
	Level   string         `json:"level"`
	Message string         `json:"message"`
	HostID  string         `json:"hostId,omitempty"`
	TaskID  string         `json:"taskId,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
}

type Progress struct {
	TaskID     string         `json:"taskId"`
	HostID     string         `json:"hostId"`
	ObservedAt time.Time      `json:"observedAt"`
	TaskType   string         `json:"tasktype"`
	Phase      string         `json:"phase"`
	Progress   *BuildProgress `json:"progress,omitempty"`
}

type BuildProgress struct {
	BuildsCompleted        int64    `json:"buildsCompleted"`
	BuildsTotal            int64    `json:"buildsTotal"`
	DownloadsCompleted     int64    `json:"downloadsCompleted"`
	DownloadsTotal         int64    `json:"downloadsTotal"`
	DownloadedBytes        int64    `json:"downloadedBytes"`
	DownloadBytesPerSecond int64    `json:"downloadBytesPerSecond"`
	Active                 []string `json:"active,omitempty"`
}

type CachePeer struct {
	NodeID   string `json:"nodeId"`
	StoreURL string `json:"storeUrl"`
}

type CacheInfo struct {
	GatewayURL string      `json:"gatewayUrl"`
	PublicKey  string      `json:"publicKey"`
	Peers      []CachePeer `json:"peers"`
}
