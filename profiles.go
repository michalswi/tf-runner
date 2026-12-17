package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

const maxProfilesFile = 1 << 20

type profile struct {
	Directory string            `json:"directory"`
	Env       map[string]string `json:"env"`
	Clear     bool              `json:"clear"`
}

type profileInfo struct {
	Name      string   `json:"name"`
	Directory string   `json:"directory"`
	EnvKeys   []string `json:"envKeys"`
	Clear     bool     `json:"clear"`
}

func defaultProfilesPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".tf-runner", "env.json")
}

// loadProfiles reads the profiles file on every call so edits apply to the next run.
// A missing file simply means there are no profiles.
func (s *server) loadProfiles() (map[string]profile, error) {
	profiles := map[string]profile{}
	if s.profilesPath == "" {
		return profiles, nil
	}
	file, err := os.Open(s.profilesPath)
	if errors.Is(err, os.ErrNotExist) {
		return profiles, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", s.profilesPath, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProfilesFile+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.profilesPath, err)
	}
	if len(data) > maxProfilesFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", s.profilesPath, maxProfilesFile)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profiles); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", s.profilesPath, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("invalid %s: expected a single JSON object", s.profilesPath)
	}
	return profiles, nil
}

// listProfiles never returns environment values; those stay on the server.
func (s *server) listProfiles(w http.ResponseWriter, req *http.Request) {
	result := struct {
		Path     string        `json:"path"`
		Profiles []profileInfo `json:"profiles"`
		Error    string        `json:"error,omitempty"`
	}{Path: s.profilesPath, Profiles: []profileInfo{}}
	profiles, err := s.loadProfiles()
	if err != nil {
		result.Error = err.Error()
	}
	for name, item := range profiles {
		keys := make([]string, 0, len(item.Env))
		for key := range item.Env {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		result.Profiles = append(result.Profiles, profileInfo{Name: name, Directory: item.Directory, EnvKeys: keys, Clear: item.Clear})
	}
	sort.Slice(result.Profiles, func(i, j int) bool { return result.Profiles[i].Name < result.Profiles[j].Name })
	sendJSON(w, 200, result)
}
