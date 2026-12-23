// Package wire holds the request and response types of the HTTP API that are not
// records. Servers and every interface share them; it has no other dependencies.
package wire

import (
	"time"

	"nixmox/internal/records"
)

// Page is the envelope of every list response.
type Page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next,omitempty"`
}

type HealthCheck struct {
	Status string `json:"status"` // healthy, unhealthy or not-applicable
	Error  string `json:"error,omitempty"`
}

type Health struct {
	NodeID      string                             `json:"nodeId"`
	Name        string                             `json:"name"`
	ClusterID   string                             `json:"clusterId,omitempty"`
	Membership  records.MemberStatus               `json:"membership"`
	Environment records.Environment                `json:"environment"`
	Version     string                             `json:"version"`
	Status      string                             `json:"status"` // starting, online, disconnected, stopping
	CheckedAt   time.Time                          `json:"checkedAt"`
	Checks      map[string]HealthCheck             `json:"checks"`
	Components  map[string]records.ComponentHealth `json:"components"`
	Endpoints   []records.Endpoint                 `json:"endpoints"`
	Resuming    []string                           `json:"resumeTaskIds,omitempty"`
}

// ClusterConfirm repeats the cluster id for irreversible requests.
type ClusterConfirm struct {
	Confirm string   `json:"confirm"`
	NodeIDs []string `json:"nodeIds,omitempty"`
}

// HostView joins the desired and observed records of one host.
type HostView struct {
	records.Member
	BootstrapOwner bool                `json:"bootstrapOwner"`
	Environment    records.Environment `json:"environment"`
	Online         bool                `json:"online"`
	Observed       *records.Host       `json:"observed"`
}

type InstallMethods struct {
	Prepare  []records.Method `json:"prepare"`
	Finalize []records.Method `json:"finalize"`
}

type WifiConnect struct {
	SSID     string `json:"ssid"`
	Password string `json:"password,omitempty"`
}

type RepoView struct {
	records.Repo
	Status *records.RepoStatus `json:"status,omitempty"`
}

// RecipeEdit creates a recipe or a changed version of one.
type RecipeEdit struct {
	Name       string                   `json:"name,omitempty"`
	Definition records.RecipeDefinition `json:"definition"`
}

// ConfigurationChanged is a stored version, with the task that collects what it
// still misses.
type ConfigurationChanged struct {
	Configuration records.Configuration `json:"configuration"`
	Task          *records.Task         `json:"task,omitempty"`
}

// PublishRequest pushes a rendered configuration to its repository.
type PublishRequest struct {
	Version int    `json:"version,omitempty"`
	Mode    string `json:"mode"`
	Message string `json:"message,omitempty"`
	HostID  string `json:"hostId,omitempty"` // host with push access; default: this one
}

// BuildRequest builds a flake attribute, or a configuration's system.
type BuildRequest struct {
	HostID        string              `json:"hostId,omitempty"`
	Configuration *records.VersionRef `json:"configuration,omitempty"`
	RepoID        string              `json:"repoId,omitempty"`
	SHA           string              `json:"sha,omitempty"`
	FlakeDir      string              `json:"flakeDir,omitempty"`
	Installable   string              `json:"installable,omitempty"`
}

// DeployRequest deploys the assigned configuration, or assigns another first.
type DeployRequest struct {
	Configuration *records.VersionRef `json:"configuration,omitempty"`
	BuildHostID   string              `json:"buildHostId,omitempty"`
	AutoApprove   bool                `json:"autoApprove,omitempty"`
	FinalizeID    string              `json:"finalizeId,omitempty"`
}

// NewConfiguration describes a configuration to create: from a recipe, or an
// existing flake configuration.
type NewConfiguration struct {
	Name               string              `json:"name"`
	Recipe             *records.VersionRef `json:"recipe,omitempty"`
	RepoID             string              `json:"repoId"`
	SHA                string              `json:"sha,omitempty"`
	FlakeDir           string              `json:"flakeDir,omitempty"`
	FlakeConfiguration string              `json:"flakeConfiguration,omitempty"`
	Fields             map[string]any      `json:"fields,omitempty"`
}

// ConfigurationChange describes the next version of a configuration.
type ConfigurationChange struct {
	BaseVersion int                 `json:"baseVersion,omitempty"` // refuse if a newer version exists
	Fields      map[string]any      `json:"fields,omitempty"`
	Recipe      *records.VersionRef `json:"recipe,omitempty"` // adopt this recipe version
	SHA         string              `json:"sha,omitempty"`    // new target commit, or "latest"
	Refresh     []string            `json:"refresh,omitempty"`
}

// ConfigurationForm is a configuration with the state of its input fields.
type ConfigurationForm struct {
	records.Configuration
	Fields   []records.FieldState `json:"fields"`
	Versions []int                `json:"versions"`
}

type WifiNetwork struct {
	SSID          string `json:"ssid"`
	Security      string `json:"security"`
	SignalPercent int    `json:"signalPercent"`
	Connected     bool   `json:"connected"`
}

type WifiListing struct {
	HostID    string        `json:"hostId"`
	Interface string        `json:"interface"`
	Networks  []WifiNetwork `json:"networks"`
}

// EnrollmentRequest names the other side by discovery or by address. In a
// cluster, ContactHost chooses the member that talks to the node.
type EnrollmentRequest struct {
	DiscoveryID string `json:"discoveryId,omitempty"`
	Address     string `json:"address,omitempty"`
	ContactHost string `json:"contactHost,omitempty"`
}

// QuorumPeer is one server of the metadata group.
type QuorumPeer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Current bool   `json:"current"`
	Offline bool   `json:"offline"`
}

// Quorum describes the NATS servers of the cluster as one of them sees it.
type Quorum struct {
	Leader      string       `json:"leader"`
	Peers       []QuorumPeer `json:"peers"`
	Size        int          `json:"size"`
	Needed      int          `json:"needed"`
	Online      int          `json:"online"`
	Replicas    int          `json:"replicas"`
	StableHosts int          `json:"stableHosts"`
	Settled     bool         `json:"settled"` // every stream has its replicas in place
	Waiting     string       `json:"waiting,omitempty"`
}

// Change says that a record changed, so interfaces can fetch it again.
type Change struct {
	Bucket  string `json:"bucket"`
	Key     string `json:"key"`
	Deleted bool   `json:"deleted,omitempty"`
}
