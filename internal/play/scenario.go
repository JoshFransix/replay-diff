package play

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
)

var (
	placeholder = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
	savedName   = regexp.MustCompile(`^[A-Za-z_]\w*$`)
	methods     = []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
	}
)

type Scenario struct {
	Name  string `yaml:"name"`
	Steps []Step `yaml:"steps"`
}

type Step struct {
	Request string              `yaml:"request"`
	Headers map[string]string   `yaml:"headers"`
	JSON    any                 `yaml:"json"`
	Save    map[string]jsonPath `yaml:"save"`

	method, path string
}

func LoadDir(dir string) ([]Scenario, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.yml"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no scenarios in %s, add at least one .yml file", dir)
	}
	slices.Sort(files)
	seen := map[string]string{}
	var all []Scenario
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		s, err := Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if other, ok := seen[s.Name]; ok {
			return nil, fmt.Errorf("%s and %s are both named %q, names must be unique", other, file, s.Name)
		}
		seen[s.Name] = file
		all = append(all, *s)
	}
	return all, nil
}

func Parse(raw []byte) (*Scenario, error) {
	s := &Scenario{}
	if err := yaml.NewDecoder(bytes.NewReader(raw), yaml.Strict()).Decode(s); err != nil {
		return nil, err
	}
	if s.Name == "" {
		return nil, errors.New("name is missing")
	}
	if len(s.Steps) == 0 {
		return nil, errors.New("steps is empty")
	}
	saved := map[string]bool{}
	for i := range s.Steps {
		if err := s.Steps[i].prepare(saved); err != nil {
			return nil, fmt.Errorf("step %d: %w", i+1, err)
		}
	}
	return s, nil
}

func (s *Step) prepare(saved map[string]bool) error {
	method, path, ok := strings.Cut(strings.TrimSpace(s.Request), " ")
	path = strings.TrimSpace(path)
	if !ok || !slices.Contains(methods, method) || !strings.HasPrefix(path, "/") {
		return fmt.Errorf("request %q must look like GET /path", s.Request)
	}
	s.method, s.path = method, path

	texts := []string{path}
	for name, v := range s.Headers {
		if strings.EqualFold(name, "Host") {
			return errors.New("the Host header cannot be set, both sides must be called by the same name")
		}
		texts = append(texts, v)
	}
	texts = append(texts, collectStrings(s.JSON)...)
	for _, text := range texts {
		for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
			if !saved[m[1]] {
				return fmt.Errorf("{{%s}} is used before any step saves it", m[1])
			}
		}
	}
	for name := range s.Save {
		if !savedName.MatchString(name) {
			return fmt.Errorf("saved name %q may only use letters, digits and underscores", name)
		}
		saved[name] = true
	}
	return nil
}

func collectStrings(v any) []string {
	var out []string
	switch v := v.(type) {
	case string:
		out = append(out, v)
	case []any:
		for _, item := range v {
			out = append(out, collectStrings(item)...)
		}
	case map[string]any:
		for _, item := range v {
			out = append(out, collectStrings(item)...)
		}
	}
	return out
}
