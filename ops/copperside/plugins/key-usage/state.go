package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
	_ "time/tzdata"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const defaultFile = "plugin-data/key-usage.json"

type config struct {
	File string `yaml:"state_file"`
	Zone string `yaml:"timezone"`
	Days int    `yaml:"retention_days"`
}
type counts struct {
	Requests  int64 `json:"requests"`
	Failed    int64 `json:"failed"`
	Input     int64 `json:"input"`
	Cached    int64 `json:"cached"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Total     int64 `json:"total"`
}

func (c *counts) add(x counts) {
	c.Requests += x.Requests
	c.Failed += x.Failed
	c.Input += x.Input
	c.Cached += x.Cached
	c.Output += x.Output
	c.Reasoning += x.Reasoning
	c.Total += x.Total
}

type key struct {
	Mask string                       `json:"mask"`
	Name string                       `json:"name,omitempty"`
	Last time.Time                    `json:"last_seen"`
	Days map[string]map[string]counts `json:"days"`
}
type keys map[string]*key

func (k keys) entry(id, mask string) *key {
	if k[id] == nil {
		k[id] = &key{Mask: mask, Days: map[string]map[string]counts{}}
	}
	return k[id]
}
func (k *key) add(day, model string, c counts) {
	if k.Days[day] == nil {
		k.Days[day] = map[string]counts{}
	}
	x := k.Days[day][model]
	x.add(c)
	k.Days[day][model] = x
}

type record struct {
	APIKey, AccessProvider, Alias, Model string
	RequestedAt                          time.Time
	Failed                               bool
	Detail                               struct{ InputTokens, CachedTokens, OutputTokens, ReasoningTokens, TotalTokens int64 }
}

// Ingestion only shares the pending-map lock; reporting and disk I/O use op instead.
type store struct {
	config
	loc        *time.Location
	mu         sync.Mutex
	pending    keys
	op         sync.Mutex
	data       keys
	dirty      bool
	stop, done chan struct{}
}

var current struct {
	sync.RWMutex
	s *store
}

func configure(data []byte) error {
	cfg := config{defaultFile, "Europe/Moscow", 90}
	if err := yaml.Unmarshal(data, &cfg); err != nil || cfg.File == "" || cfg.Days < 1 || cfg.Days > 36500 {
		return errors.New("invalid state_file or retention_days")
	}
	loc, err := time.LoadLocation(cfg.Zone)
	if err != nil || cfg.Zone == "" {
		return errors.New("invalid timezone")
	}
	current.Lock()
	defer current.Unlock()
	old := current.s
	if old != nil && old.config == cfg {
		return nil
	}
	if old != nil {
		if err := old.flush(); err != nil {
			return err
		}
	}
	s := &store{config: cfg, loc: loc, pending: keys{}, data: keys{}, stop: make(chan struct{}), done: make(chan struct{})}
	if err := os.MkdirAll(filepath.Dir(cfg.File), 0700); err != nil {
		return err
	}
	raw, err := os.ReadFile(cfg.File)
	if err == nil {
		var state struct {
			Version int
			Keys    keys
		}
		if json.Unmarshal(raw, &state) != nil || state.Version != 1 || state.Keys == nil {
			return errors.New("invalid key-usage state (not overwritten)")
		}
		for _, k := range state.Keys {
			if k == nil || k.Days == nil {
				return errors.New("invalid key entry")
			}
		}
		s.data = state.Keys
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if old != nil {
		close(old.stop)
		<-old.done
	}
	current.s = s
	go s.run()
	return nil
}
func (s *store) run() {
	defer close(s.done)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			if err := s.flush(); err != nil {
				log.Print("key-usage: state write failed; will retry")
			}
		}
	}
}
func shutdown() {
	current.Lock()
	defer current.Unlock()
	if s := current.s; s != nil {
		close(s.stop)
		<-s.done
		if err := s.flush(); err != nil {
			log.Print("key-usage: final state write failed")
		}
		current.s = nil
	}
}
func digest(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:6]) }
func (s *store) observe(r record) {
	id, mask := digest(r.APIKey), "…"
	if r.APIKey == "" {
		mask = r.AccessProvider
		if mask == "" {
			mask = "без ключа"
		}
		id = "provider:" + digest(mask)
	} else if utf8.RuneCountInString(r.APIKey) >= 12 {
		v := []rune(r.APIKey)
		mask += string(v[len(v)-4:])
	}
	day := r.RequestedAt
	if day.IsZero() {
		day = time.Now()
	}
	model := r.Alias
	if model == "" {
		model = r.Model
	}
	if model == "" {
		model = "без модели"
	}
	d := r.Detail
	c := counts{Requests: 1, Input: d.InputTokens, Cached: d.CachedTokens, Output: d.OutputTokens, Reasoning: d.ReasoningTokens, Total: d.TotalTokens}
	if r.Failed {
		c.Failed = 1
	}
	date := day.In(s.loc).Format(time.DateOnly)
	s.mu.Lock()
	k := s.pending.entry(id, mask)
	k.add(date, model, c)
	if day.After(k.Last) {
		k.Last = day.UTC()
	}
	s.mu.Unlock()
}
func (s *store) drain() {
	s.mu.Lock()
	p := s.pending
	s.pending = keys{}
	s.mu.Unlock()
	cut := time.Now().In(s.loc).AddDate(0, 0, 1-s.Days).Format(time.DateOnly)
	for id, delta := range p {
		k := s.data.entry(id, delta.Mask)
		if delta.Last.After(k.Last) {
			k.Last = delta.Last
		}
		for day, models := range delta.Days {
			for model, c := range models {
				k.add(day, model, c)
			}
		}
		s.dirty = true
	}
	for id, k := range s.data {
		for day := range k.Days {
			if day < cut {
				delete(k.Days, day)
				s.dirty = true
			}
		}
		if len(k.Days) == 0 && k.Name == "" {
			delete(s.data, id)
			s.dirty = true
		}
	}
}
func (s *store) flush() error {
	s.op.Lock()
	defer s.op.Unlock()
	s.drain()
	if !s.dirty {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(s.File), ".key-usage-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(struct {
		Version int  `json:"version"`
		Keys    keys `json:"keys"`
	}{1, s.data})
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err == nil {
		err = os.Rename(f.Name(), s.File)
	}
	if err != nil {
		return fmt.Errorf("persist usage: %w", err)
	}
	s.dirty = false
	return nil
}
