// Package archtest проверяет граф зависимостей модуля pg: запрещённые
// пакеты не появляются транзитивно, граф модулей совпадает с разрешённым
// списком. Если проверяемого пакета нет, тест падает, а не пропускается.
package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"testing"
)

const module = "github.com/a1exv1/go-platform-pg"

type pkg struct {
	ImportPath string
	Imports    []string
	Deps       []string
}

// goList выполняет go list один раз на все тесты пакета.
var goList = sync.OnceValues(func() (map[string]pkg, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=ImportPath,Imports,Deps", module+"/...")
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
