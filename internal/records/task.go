package records

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

type TaskStatus string

const (
	Queued       TaskStatus = "queued"
	Running      TaskStatus = "running"
	ManualReview TaskStatus = "manual-review"
	Succeeded    TaskStatus = "succeeded"
	Failed       TaskStatus = "failed"
	Cancelled    TaskStatus = "cancelled"
	Unknown      TaskStatus = "unknown"
)

func (s TaskStatus) Done() bool {
	return s == Succeeded || s == Failed || s == Cancelled || s == Unknown
}

// Task types.
const (
	TaskBuild          = "build"
	TaskDeployment     = "deployment"
	TaskRollback       = "rollback"
	TaskFreshDeploy    = "fresh-deployment"
	TaskLaunch         = "launch-installer"
	TaskMedia          = "create-boot-media"
	TaskReboot         = "reboot"
	TaskShutdown       = "shutdown"
	TaskDaemonRestart  = "daemon-restart"
	TaskObserve        = "host-observation"
	TaskConfigObserve  = "configuration-observation"
	TaskPublish        = "configuration-publication"
	TaskInstallerCheck = "installer-checks"
	TaskVerifyRoutes   = "verify-routes"
	TaskPromotion      = "node-promotion"
	TaskDemotion       = "node-demotion"
	TaskRemoval        = "node-removal"
	TaskEvacuation     = "host-evacuation"
	TaskRestore        = "host-restore"
)

// ClusterOwner is the task owner for tasks run by the leader instead of one host.
const ClusterOwner = "cluster"

type TaskLink struct {
	TaskID string `json:"taskId"`
	Role   string `json:"role"`
}

type OutputLink struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type TaskLinks struct {
	ParentTaskID         string       `json:"parentTaskId,omitempty"`
	RetryOfTaskID        string       `json:"retryOfTaskId,omitempty"`
	AfterSuccessOfTaskID []string     `json:"afterSuccessOfTaskIds,omitempty"`
	ChildTasks           []TaskLink   `json:"childTasks,omitempty"`
	Outputs              []OutputLink `json:"outputs,omitempty"`
}

type Concurrency struct {
	ExclusiveResources []string `json:"exclusiveResources,omitempty"`
}

type Review struct {
	OutputID   string     `json:"outputId"`
	ApprovedAt *time.Time `json:"approvedAt"`
}

type TaskError struct {
	Message string `json:"message"`
}

// Task is the one record for every tracked operation. Its ID is
// "<owner>.<suffix>", where owner is a host id or "cluster", so the ID alone
// says which runner may write it. Writer: that runner, after creation.
type Task struct {
	ID          string                     `json:"id"`
	Type        string                     `json:"tasktype"`
	HostID      string                     `json:"hostId"` // executing host; for cluster tasks, the leader that claimed it
	Status      TaskStatus                 `json:"status"`
	CreatedAt   time.Time                  `json:"createdAt"`
	StartedAt   *time.Time                 `json:"startedAt"`
	FinishedAt  *time.Time                 `json:"finishedAt"`
	Links       TaskLinks                  `json:"links"`
	Concurrency Concurrency                `json:"concurrency"`
	Inputs      json.RawMessage            `json:"inputs"`
	Context     map[string]json.RawMessage `json:"context,omitempty"` // checkpoints
	Review      *Review                    `json:"review"`
	Result      json.RawMessage            `json:"result"`
	Error       *TaskError                 `json:"error"`
	Persist     bool                       `json:"persist"`
}

func (t Task) Owner() string {
	owner, _, _ := strings.Cut(t.ID, ".")
	return owner
}

// NewTask creates a queued task for owner. Resources may use {owner}.
func NewTask(owner, typ string, inputs any, resources ...string) Task {
	raw, _ := json.Marshal(inputs)
	t := Task{ID: owner + "." + NewID(), Type: typ, Status: Queued, CreatedAt: time.Now().UTC(), Inputs: raw}
	if owner != ClusterOwner {
		t.HostID = owner
	}
	t.Concurrency.ExclusiveResources = resources
	return t
}

// SystemResource is held by every task that changes the running system of a host.
func SystemResource(hostID string) string { return "host:" + hostID + ":system" }

// ChildID is deterministic, so a resumed parent finds its child instead of creating another.
func ChildID(owner, parentID, role string) string {
	sum := sha256.Sum256([]byte(parentID + "/" + role))
	return owner + "." + hex.EncodeToString(sum[:8])
}

// TaskControl carries operator requests to the runner. Writer: API.
type TaskControl struct {
	CancelAt        *time.Time `json:"cancelAt,omitempty"`
	ApproveOutputID string     `json:"approveOutputId,omitempty"`
	ApprovedAt      *time.Time `json:"approvedAt,omitempty"`
}

// ---- typed inputs and results, shared by API, CLI and handlers ----

type MembershipInput struct {
	NodeID   string       `json:"nodeId"`
	ToStatus MemberStatus `json:"toStatus,omitempty"`
	Force    bool         `json:"force"`
	Evacuate bool         `json:"evacuate,omitempty"`
}

type MembershipResult struct {
	MembershipStatus MemberStatus `json:"membershipStatus"`
	Replicas         int          `json:"replicas,omitempty"`
}

type PowerInput struct {
	Force    bool `json:"force"`
	Evacuate bool `json:"evacuate"`
}

// BuildInput builds flake attributes from a pin. With a recipe-backed
// configuration they come from the files rendered onto that pin.
type BuildInput struct {
	Configuration *VersionRef `json:"configuration,omitempty"`
	TargetRepo    RepoPin     `json:"targetRepo"`
	FlakeDir      string      `json:"flakeDir,omitempty"`
	Installables  []string    `json:"installables"`
}

// BuildResult lists one path per requested installable, in the same order.
type BuildResult struct {
	StorePaths []string `json:"storePaths"`
}

type DeployInput struct {
	Configuration VersionRef `json:"configuration"`
	TargetRepo    RepoPin    `json:"targetRepo"`
	BuildHostID   string     `json:"buildHostId"`
	AutoApprove   bool       `json:"autoApprove"`
	FinalizeID    string     `json:"finalizeId,omitempty"`
}

type DeployResult struct {
	Generation int                `json:"generation"`
	StorePath  string             `json:"storePath"`
	BootID     string             `json:"bootId,omitempty"`
	Validation *InstallValidation `json:"validation,omitempty"`
}

type InstallValidation struct {
	ClusterConnected         bool `json:"clusterConnected"`
	ExpectedGenerationActive bool `json:"expectedGenerationActive"`
	IdentityPreserved        bool `json:"identityPreserved"`
}

type LaunchInput struct {
	InstallerID string `json:"installerId,omitempty"`
	PrepareID   string `json:"prepareId,omitempty"`
	BuildHostID string `json:"buildHostId,omitempty"`
}

type MediaInput struct {
	Device      string `json:"device"`
	InstallerID string `json:"installerId"`
	BuildHostID string `json:"buildHostId"`
}

type PublishInput struct {
	Configuration VersionRef `json:"configuration"`
	TargetRepo    RepoPin    `json:"targetRepo"`
	Mode          string     `json:"mode"` // commit or pull-request
	Message       string     `json:"message,omitempty"`
}

type PublishResult struct {
	CommitSHA      string `json:"commitSha"`
	Branch         string `json:"branch"`
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	CompareURL     string `json:"compareUrl,omitempty"` // when the pull request must be opened by hand
}

type ObserveInput struct {
	Kind          string `json:"kind"` // disks, hardware, age-key
	NoFileSystems bool   `json:"noFileSystems,omitempty"`
}

type ConfigObserveInput struct {
	Configuration VersionRef `json:"configuration"`
	Names         []string   `json:"names,omitempty"` // force recollection of these
}

type ConfigObserveResult struct {
	Configuration VersionRef        `json:"configuration"`
	Collected     []string          `json:"collected"`
	Failed        map[string]string `json:"failed,omitempty"`
}

type RebootResult struct {
	BootID      string    `json:"bootId"`
	ValidatedAt time.Time `json:"validatedAt"`
}

type RestartResult struct {
	StartedAt time.Time `json:"startedAt"`
	Version   string    `json:"version"`
}

type LaunchResult struct {
	Method           string       `json:"method"`
	Environment      Environment  `json:"environment"`
	BootID           string       `json:"bootId"`
	MembershipStatus MemberStatus `json:"membershipStatus"`
}

type CheckInput struct {
	InstallerID string `json:"installerId,omitempty"`
}

// CheckResult ranks installers and methods for one host, best first.
type CheckResult struct {
	System     string  `json:"system"`
	Board      string  `json:"board,omitempty"`
	Firmware   string  `json:"firmware"`
	Installers []Check `json:"installers"`
	Prepare    []Check `json:"prepare"`
	Finalize   []Check `json:"finalize"`
}

type Disk struct {
	Device string `json:"device"` // kernel name, such as /dev/nvme0n1
	Path   string `json:"path"`   // stable name below /dev/disk/by-id, when there is one
	Size   string `json:"size"`
	Bytes  int64  `json:"bytes"`
	Model  string `json:"model,omitempty"`
	Serial string `json:"serial,omitempty"`
	InUse  bool   `json:"inUse"`
}

// ---- task outputs ----

type Generation struct {
	Generation int    `json:"generation,omitempty"`
	StorePath  string `json:"storePath"`
}

type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type PackageUpdate struct {
	Name        string `json:"name"`
	FromVersion string `json:"fromVersion"`
	ToVersion   string `json:"toVersion"`
}

type PackageDiff struct {
	Added   []Package       `json:"added"`
	Removed []Package       `json:"removed"`
	Updated []PackageUpdate `json:"updated"`
}

// Output is a displayable artifact attached to a task.
type Output struct {
	ID       string      `json:"id"`
	TaskID   string      `json:"taskId"`
	Kind     string      `json:"kind"`
	Current  Generation  `json:"current"`
	Proposed Generation  `json:"proposed"`
	Packages PackageDiff `json:"packages"`
}
