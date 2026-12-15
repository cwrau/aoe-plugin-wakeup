package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cwrau/aoe-plugin-wakeup/internal/model"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

const MaxDone = 500

type Store struct{ dir string }

func New(dir string) *Store { return &Store{dir: dir} }

func (s *Store) Dir() string { return s.dir }

func (s *Store) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("invalid wakeup id %q", id)
	}
	return filepath.Join(s.dir, id+".json"), nil
}

func WriteJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

func (s *Store) Put(r model.Record) error {
	p, err := s.path(r.ID)
	if err != nil {
		return err
	}
	return WriteJSON(p, r)
}

func (s *Store) Get(id string) (model.Record, bool, error) {
	p, err := s.path(id)
	if err != nil {
		return model.Record{}, false, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return model.Record{}, false, nil
	}
	if err != nil {
		return model.Record{}, false, err
	}
	var r model.Record
	if err := json.Unmarshal(data, &r); err != nil {
		return model.Record{}, false, fmt.Errorf("record %s: %w", id, err)
	}
	return r, true, nil
}

func (s *Store) List() ([]model.Record, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []model.Record
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		r, ok, err := s.Get(strings.TrimSuffix(name, ".json"))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, errors.Join(errs...)
}

func (s *Store) Retire(id, status, at string) error {
	r, ok, err := s.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no pending wakeup %s", id)
	}
	r.Status, r.Finished = status, at
	if err := WriteJSON(filepath.Join(s.dir, "done", id+".json"), r); err != nil {
		return err
	}
	p, _ := s.path(id)
	if err := os.Remove(p); err != nil {
		return err
	}
	return s.pruneDone()
}

func (s *Store) pruneDone() error {
	dir := filepath.Join(s.dir, "done")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type finished struct {
		name string
		mod  time.Time
	}
	var all []finished
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		all = append(all, finished{e.Name(), info.ModTime()})
	}
	if len(all) <= MaxDone {
		return nil
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mod.Before(all[j].mod) })
	var errs []error
	for _, f := range all[:len(all)-MaxDone] {
		if err := os.Remove(filepath.Join(dir, f.name)); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
