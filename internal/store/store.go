package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bitwool/forklet/internal/model"
)

// ValidationError describes a single field validation failure.
type ValidationError struct {
	Field   string
	Message string
}

// ValidationErrors collects multiple field errors so forms can render both summary and inline messages.
type ValidationErrors []ValidationError

func (ve ValidationErrors) Error() string {
	var parts []string
	for _, e := range ve {
		parts = append(parts, fmt.Sprintf("%s: %s", e.Field, e.Message))
	}
	return strings.Join(parts, "; ")
}

// ValidateSubscription enforces P0 input rules: non-empty name, HTTPS URL,
// port in [1024, 65535] without duplicates, and valid RE2 regular expression.
func ValidateSubscription(sub model.Subscription, existing []model.Subscription) ValidationErrors {
	var errs ValidationErrors

	if strings.TrimSpace(sub.Name) == "" {
		errs = append(errs, ValidationError{Field: "name", Message: "订阅名称不能为空"})
	}

	rawURL := strings.TrimSpace(sub.URL)
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		errs = append(errs, ValidationError{Field: "url", Message: "仅允许有效的 https:// 订阅地址"})
	}

	if sub.Port < 1024 || sub.Port > 65535 {
		errs = append(errs, ValidationError{Field: "port", Message: "固定端口须在 1024 到 65535 之间"})
	} else {
		for _, other := range existing {
			if other.ID != sub.ID && other.Port == sub.Port {
				errs = append(errs, ValidationError{
					Field:   "port",
					Message: fmt.Sprintf("端口 %d 已被订阅 %q 占用", sub.Port, other.Name),
				})
				break
			}
		}
	}

	if sub.FilterRegex != "" {
		if _, err := regexp.Compile(sub.FilterRegex); err != nil {
			errs = append(errs, ValidationError{Field: "filter_regex", Message: "正则表达式语法无效"})
		}
	}

	return errs
}

type fileSchema struct {
	Version       int                  `json:"version"`
	Subscriptions []model.Subscription `json:"subscriptions"`
}

// Store persists subscriptions and last-valid snapshots atomically in JSON.
type Store struct {
	mu   sync.RWMutex
	path string
	subs []model.Subscription
}

// Open loads existing subscriptions from path (or initializes an empty store if missing).
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, err
	}
	var doc fileSchema
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse store %s: %w", path, err)
	}
	s.subs = doc.Subscriptions
	return s, nil
}

// List returns a copy of all subscriptions with cloned node slices.
// Callers must not mutate nested Node.Fields maps in place.
func (s *Store) List() []model.Subscription {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]model.Subscription, len(s.subs))
	for i, sub := range s.subs {
		out[i] = cloneSubscription(sub)
	}
	return out
}

// Get returns a copy of a subscription by ID.
func (s *Store) Get(id string) (model.Subscription, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sub := range s.subs {
		if sub.ID == id {
			return cloneSubscription(sub), true
		}
	}
	return model.Subscription{}, false
}

func cloneSubscription(sub model.Subscription) model.Subscription {
	if len(sub.LastCompliantNodes) > 0 {
		sub.LastCompliantNodes = append([]model.Node(nil), sub.LastCompliantNodes...)
	}
	if len(sub.LastValidNodes) > 0 {
		sub.LastValidNodes = append([]model.Node(nil), sub.LastValidNodes...)
	}
	if len(sub.LastPipeline.DroppedReasons) > 0 {
		sub.LastPipeline.DroppedReasons = append([]string(nil), sub.LastPipeline.DroppedReasons...)
	}
	return sub
}

// Upsert validates and creates or updates a subscription.
// Existing last-valid snapshot metadata is preserved when updating editable fields.
func (s *Store) Upsert(sub model.Subscription) (model.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sub.Name = strings.TrimSpace(sub.Name)
	sub.URL = strings.TrimSpace(sub.URL)
	if sub.ID == "" {
		sub.ID = newSubID()
	}

	if errs := ValidateSubscription(sub, s.subs); len(errs) > 0 {
		return model.Subscription{}, errs
	}

	updated := false
	for i := range s.subs {
		if s.subs[i].ID == sub.ID {
			prev := s.subs[i]
			// Preserve Enabled so editing metadata never overwrites a concurrent toggle.
			sub.Enabled = prev.Enabled
			if prev.URL == sub.URL {
				sub.ManualNode = prev.ManualNode
				sub.LastCompliantNodes = prev.LastCompliantNodes
				sub.LastValidNodes = prev.LastValidNodes
				sub.LastValidAt = prev.LastValidAt
				sub.LastFetchAt = prev.LastFetchAt
				sub.LastFetchErr = prev.LastFetchErr
				sub.LastPipeline = prev.LastPipeline
			} else {
				// URL changed: discard previous subscription's cached nodes and manual pin.
				sub.ManualNode = ""
				sub.LastCompliantNodes = nil
				sub.LastValidNodes = nil
				sub.LastValidAt = time.Time{}
				sub.LastFetchAt = time.Time{}
				sub.LastFetchErr = ""
				sub.LastPipeline = model.PipelineStats{}
			}
			s.subs[i] = sub
			updated = true
			break
		}
	}
	if !updated {
		s.subs = append(s.subs, sub)
	}

	if err := s.saveLocked(); err != nil {
		return model.Subscription{}, err
	}
	return sub, nil
}

// SetEnabled toggles a subscription's enabled flag without altering its fixed port.
func (s *Store) SetEnabled(id string, enabled bool) (model.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.subs {
		if s.subs[i].ID == id {
			s.subs[i].Enabled = enabled
			if err := s.saveLocked(); err != nil {
				return model.Subscription{}, err
			}
			return s.subs[i], nil
		}
	}
	return model.Subscription{}, fmt.Errorf("subscription %q not found", id)
}

// SetManualNode pins a subscription to a specific node name (empty string restores auto url-test).
func (s *Store) SetManualNode(id, nodeName string) (model.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.subs {
		if s.subs[i].ID == id {
			s.subs[i].ManualNode = strings.TrimSpace(nodeName)
			if err := s.saveLocked(); err != nil {
				return model.Subscription{}, err
			}
			return s.subs[i], nil
		}
	}
	return model.Subscription{}, fmt.Errorf("subscription %q not found", id)
}

// RecordFetchSuccess stores a new valid snapshot (including compliant nodes and valid zero-match empty slices).
func (s *Store) RecordFetchSuccess(id string, compliant []model.Node, matched []model.Node, stats model.PipelineStats, now time.Time) (model.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.subs {
		if s.subs[i].ID == id {
			s.subs[i].LastCompliantNodes = compliant
			s.subs[i].LastValidNodes = matched
			s.subs[i].LastValidAt = now
			s.subs[i].LastFetchAt = now
			s.subs[i].LastFetchErr = ""
			s.subs[i].LastPipeline = stats
			if err := s.saveLocked(); err != nil {
				return model.Subscription{}, err
			}
			return s.subs[i], nil
		}
	}
	return model.Subscription{}, fmt.Errorf("subscription %q not found", id)
}

// ApplyFilteredNodes updates LastValidNodes and match stats after re-evaluating FilterRegex locally.
func (s *Store) ApplyFilteredNodes(id string, matched []model.Node) (model.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.subs {
		if s.subs[i].ID == id {
			s.subs[i].LastValidNodes = matched
			s.subs[i].LastPipeline.MatchedCount = len(matched)
			s.subs[i].LastPipeline.EmptyMatch = len(matched) == 0
			if err := s.saveLocked(); err != nil {
				return model.Subscription{}, err
			}
			return s.subs[i], nil
		}
	}
	return model.Subscription{}, fmt.Errorf("subscription %q not found", id)
}

// RecordFetchFailure records a fetch/parse failure while preserving LastValidNodes intact.
func (s *Store) RecordFetchFailure(id string, errMsg string, now time.Time) (model.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.subs {
		if s.subs[i].ID == id {
			s.subs[i].LastFetchAt = now
			s.subs[i].LastFetchErr = errMsg
			if err := s.saveLocked(); err != nil {
				return model.Subscription{}, err
			}
			return s.subs[i], nil
		}
	}
	return model.Subscription{}, fmt.Errorf("subscription %q not found", id)
}

// Delete removes a subscription by ID.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.subs {
		if s.subs[i].ID == id {
			s.subs = append(s.subs[:i], s.subs[i+1:]...)
			return s.saveLocked()
		}
	}
	return fmt.Errorf("subscription %q not found", id)
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(fileSchema{
		Version:       1,
		Subscriptions: s.subs,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, s.path)
}

func newSubID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "sub-" + hex.EncodeToString(b[:])
}
