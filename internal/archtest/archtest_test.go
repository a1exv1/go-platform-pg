// Package archtest проверяет граф зависимостей модуля pg: запрещённые
// пакеты не появляются транзитивно, граф модулей совпадает с разрешённым
// списком. Если проверяемого пакета нет, тест падает, а не пропускается.
package archtest

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
)

const module = "github.com/a1exv1/go-platform-pg"

type pkg struct {
	ImportPath string
	Imports    []string
	Deps       []string
	Module     *struct{ Path string }
}

// goList выполняет go list один раз на все тесты пакета.
var goList = sync.OnceValues(func() (map[string]pkg, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=ImportPath,Imports,Deps,Module", module+"/...")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w\n%s", err, stderr.String())
	}
	pkgs := map[string]pkg{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode go list: %w", err)
		}
		pkgs[p.ImportPath] = p
	}
	return pkgs, nil
})

// lookup возвращает пакет по пути. Если пакета нет, тест падает: иначе
// переименование молча отключило бы проверки.
func lookup(t *testing.T, path string) (pkg, map[string]pkg) {
	t.Helper()
	pkgs, err := goList()
	if err != nil {
		t.Fatal(err)
	}
	p, ok := pkgs[path]
	if !ok {
		t.Fatalf("пакет %s не найден: проверки графа не выполнены", path)
	}
	return p, pkgs
}

func TestPackageExists(t *testing.T) {
	t.Parallel()
	lookup(t, module)
}

// forbiddenForPg — префиксы пакетов, которых нет в графе пакета pg.
var forbiddenForPg = []string{
	"google.golang.org/grpc",
	"github.com/testcontainers",
	"github.com/docker",
	"github.com/moby",
	"github.com/prometheus",
	"github.com/a1exv1/go-platform-otelx",
	"github.com/hashicorp",
	"go.opentelemetry.io/otel/sdk",
	"github.com/riverqueue",
	module + "/pgtest",
}

// allowedCore — пакеты ядра, которые pg может (транзитивно) импортировать.
var allowedCore = []string{"lifecycle", "health", "config"}

const corePrefix = "github.com/a1exv1/go-platform-core/"

func hasPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func TestPgPackageGraph(t *testing.T) {
	t.Parallel()
	p, _ := lookup(t, module)
	for _, dep := range p.Deps {
		for _, f := range forbiddenForPg {
			if hasPrefix(dep, f) {
				t.Errorf("пакет pg зависит от %s (запрещено: %s)", dep, f)
			}
		}
		if rest, ok := strings.CutPrefix(dep, corePrefix); ok {
			top, _, _ := strings.Cut(rest, "/")
			if top == "internal" {
				continue
			}
			if !slices.Contains(allowedCore, top) {
				t.Errorf("пакет pg зависит от %s: из ядра разрешены %v", dep, allowedCore)
			}
		}
	}
}

func TestPgtestPackageGraph(t *testing.T) {
	t.Parallel()
	p, _ := lookup(t, module+"/pgtest")
	for _, dep := range p.Deps {
		if hasPrefix(dep, "google.golang.org/grpc") {
			t.Errorf("пакет pgtest зависит от %s: gRPC в графе пакетов запрещён", dep)
		}
	}
}

type testImports struct {
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

func listTestImports(t *testing.T, tags string) testImports {
	t.Helper()
	out, err := exec.Command("go", "list", "-tags", tags, "-json=ImportPath,Imports,TestImports,XTestImports", module).Output()
	if err != nil {
		t.Fatalf("go list -tags %q: %v", tags, err)
	}
	var ti testImports
	if err := json.Unmarshal(out, &ti); err != nil {
		t.Fatal(err)
	}
	if ti.ImportPath != module {
		t.Fatalf("пакет %s не найден", module)
	}
	return ti
}

func TestPgDoesNotImportPgtestOutsideIntegrationTests(t *testing.T) {
	t.Parallel()
	const pgtest = module + "/pgtest"
	plain := listTestImports(t, "")
	for name, imports := range map[string][]string{
		"Imports":      plain.Imports,
		"TestImports":  plain.TestImports,
		"XTestImports": plain.XTestImports,
	} {
		if slices.Contains(imports, pgtest) {
			t.Errorf("без тега integration %s пакета pg содержит pgtest", name)
		}
	}
	tagged := listTestImports(t, "integration")
	if slices.Contains(tagged.Imports, pgtest) || slices.Contains(tagged.TestImports, pgtest) {
		t.Error("pgtest импортируется пакетом pg или его внутренними тестами")
	}
	if !slices.Contains(tagged.XTestImports, pgtest) {
		t.Error("интеграционные тесты pg не импортируют pgtest: проверка устарела")
	}
}

//go:embed modules.txt
var modulesTxt string

const testcontainersOnly = "только через testcontainers"

// allowedModules читает modules.txt: модуль → помечен ли он «только через
// testcontainers».
func allowedModules(t *testing.T) map[string]bool {
	t.Helper()
	allowed := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(modulesTxt))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		path, note, _ := strings.Cut(line, "#")
		allowed[strings.TrimSpace(path)] = strings.TrimSpace(note) == testcontainersOnly
	}
	return allowed
}

func TestModuleGraphAllowed(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-m", "all").Output()
	if err != nil {
		t.Fatalf("go list -m all: %v", err)
	}
	allowed := allowedModules(t)
	p, pkgs := lookup(t, module)
	pgModules := map[string]bool{}
	for _, dep := range p.Deps {
		if d, ok := pkgs[dep]; ok && d.Module != nil {
			pgModules[d.Module.Path] = true
		}
	}
	for line := range strings.Lines(string(out)) {
		path, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if path == "" || path == module {
			continue
		}
		tcOnly, ok := allowed[path]
		if !ok {
			t.Errorf("модуль %s не в internal/archtest/modules.txt: проверьте, откуда он (go mod why -m %s), и добавьте осознанно", path, path)
			continue
		}
		if tcOnly && pgModules[path] {
			t.Errorf("модуль %s помечен «%s», но даёт пакеты в граф пакета pg", path, testcontainersOnly)
		}
	}
}
