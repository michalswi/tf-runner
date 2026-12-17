package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"unicode/utf8"
)

type project struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Source    string `json:"source"`
	Directory string `json:"directory,omitempty"`
	Profile   string `json:"profile,omitempty"`
}

type projectFile struct {
	Projects []project `json:"projects"`
}

var projectIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (data projectFile) validate() error {
	if len(data.Projects) == 0 {
		return errors.New("at least one project is required")
	}
	seen := make(map[string]bool)
	for _, p := range data.Projects {
		if !projectIDPattern.MatchString(p.ID) || seen[p.ID] {
			return errors.New("project IDs must be unique 32-character lowercase hex strings")
		}
		seen[p.ID] = true
		if utf8.RuneCountInString(p.Name) > 100 {
			return errors.New("project names cannot exceed 100 characters")
		}
		if !(p.Source == "manual" && p.Profile == "" || p.Source == "profile" && p.Directory == "") {
			return errors.New("a project must use a manual directory or a profile")
		}
	}
	return nil
}

func initializeProjects(path string) (projectFile, error) {
	var id [16]byte
	rand.Read(id[:])
	data := projectFile{Projects: []project{{ID: fmt.Sprintf("%x", id), Name: "New project", Source: "manual"}}}
	return data, writeProjects(path, data)
}

func readProjects(path string) (projectFile, error) {
	var data projectFile
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return initializeProjects(path)
	}
	if err != nil {
		return data, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&data); err == io.EOF {
		return initializeProjects(path)
	} else if err != nil {
		return data, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return data, errors.New("expected a single JSON object")
	}
	return data, data.validate()
}

func writeProjects(path string, data projectFile) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".projects-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (data projectFile) revision() string {
	hash := sha256.New()
	json.NewEncoder(hash).Encode(data)
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func (s *server) handleProjects(w http.ResponseWriter, req *http.Request) {
	var input struct {
		projectFile
		Revision string `json:"revision"`
	}
	if req.Method == http.MethodPost {
		if !decode(w, req, &input) {
			return
		}
		if err := input.validate(); err != nil {
			apiError(w, 400, err.Error())
			return
		}
	}
	s.projectsMu.Lock()
	defer s.projectsMu.Unlock()
	data, err := readProjects(s.projectsPath)
	if err != nil {
		apiError(w, 500, "load projects.json: "+err.Error())
		return
	}
	if req.Method == http.MethodPost {
		if input.Revision != data.revision() {
			apiError(w, 409, "Projects changed elsewhere. Copy unsaved edits and reload this page.")
			return
		}
		data = input.projectFile
		if err := writeProjects(s.projectsPath, data); err != nil {
			apiError(w, 500, "save projects.json: "+err.Error())
			return
		}
	}
	sendJSON(w, 200, map[string]any{"projects": data.Projects, "revision": data.revision()})
}
