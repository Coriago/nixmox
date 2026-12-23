// Package localstate persists the few facts a node needs before NATS is reachable:
// its identity, its cluster, which servers to start and how to reach its peers.
// In a cluster it is a copy of NATS records, never a second source of truth.
package localstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"nixmox/internal/records"
)

const FileName = "state.json"

type State struct {
	NodeID        string             `json:"nodeId"`
	Name          string             `json:"name"`
	Cluster       *Cluster           `json:"cluster"`
	Enrollment    *PendingEnrollment `json:"enrollment,omitempty"`
	ResumeTaskIDs []string           `json:"resumeTaskIds"` // tasks expected to continue after a transition
}

type Cluster struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Status      records.MemberStatus  `json:"status"`
	Servers     records.ServerIntents `json:"servers"`
	ServerNames ServerNames           `json:"serverNames"`
	StableCount int                   `json:"stableCount"`
	Peers       []records.Peer        `json:"peers"`
	Creating    bool                  `json:"creating,omitempty"` // cluster records are not written yet
}

// ServerNames identify one incarnation each: a retired server never returns
// under the same name, because NATS remembers removed peers.
type ServerNames struct {
	Primary   string `json:"primary,omitempty"`
	Bootstrap string `json:"bootstrap,omitempty"`
}

func (n *ServerNames) Of(k records.ServerKind) *string {
	if k == records.Bootstrap {
		return &n.Bootstrap
	}
	return &n.Primary
}

// PendingEnrollment is kept until the enrollment completes or is rejected.
type PendingEnrollment struct {
	RequestID string `json:"requestId"`
	Contact   string `json:"contact"` // HTTP endpoint of the contact host
	ClusterID string `json:"clusterId,omitempty"`
}

type Store struct {
	dir  string
	lock *os.File
	mu   sync.Mutex
	s    State
}

// Open loads or initializes state in dir and locks it for this process. Existing
// but unreadable state is an error, never a reason to become a new node.
func Open(dir, name string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("state directory %s is used by another daemon: %w", dir, err)
	}
	st := &Store{dir: dir, lock: lock}
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		st.s = State{NodeID: records.NewID(), Name: name}
	case err != nil:
		lock.Close()
		return nil, err
	default:
		if err := json.Unmarshal(raw, &st.s); err != nil || st.s.NodeID == "" {
			lock.Close()
			return nil, fmt.Errorf("corrupt node state in %s: %v", dir, err)
		}
		if name != "" {
			st.s.Name = name
		}
	}
	if err := st.save(); err != nil {
		lock.Close()
		return nil, err
	}
	return st, nil
}

func (s *Store) Close() error { return s.lock.Close() }
func (s *Store) Dir() string  { return s.dir }

// Get returns a deep copy.
func (s *Store) Get() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.s)
}

// Update changes the state and persists it before returning.
func (s *Store) Update(fn func(*State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.s)
	fn(&next)
	prev := s.s
	s.s = next
	if err := s.save(); err != nil {
		s.s = prev
		return err
	}
	return nil
}

// UpdateCluster changes the cluster section, if the node is still in a cluster.
func (s *Store) UpdateCluster(fn func(*Cluster)) error {
	return s.Update(func(st *State) {
		if st.Cluster != nil {
			fn(st.Cluster)
		}
	})
}

func (s *Store) AddResume(id string) error {
	return s.Update(func(st *State) {
		if !slices.Contains(st.ResumeTaskIDs, id) {
			st.ResumeTaskIDs = append(st.ResumeTaskIDs, id)
		}
	})
}

func (s *Store) DropResume(id string) error {
	if !slices.Contains(s.Get().ResumeTaskIDs, id) {
		return nil
	}
	return s.Update(func(st *State) {
		st.ResumeTaskIDs = slices.DeleteFunc(st.ResumeTaskIDs, func(v string) bool { return v == id })
	})
}

func clone(in State) State {
	raw, _ := json.Marshal(in)
	var out State
	_ = json.Unmarshal(raw, &out)
	return out
}

func (s *Store) save() error {
	raw, err := json.MarshalIndent(s.s, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(filepath.Join(s.dir, FileName), raw, 0o600)
}

// WriteFile replaces path atomically and durably.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
