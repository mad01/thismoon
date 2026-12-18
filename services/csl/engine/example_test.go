package engine_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/mad01/thismoon/services/csl/engine"
)

// Example indexes one checkout and searches it. The checkout and the index
// dir are temp folders here; a real caller names its own.
func Example() {
	tmp, err := os.MkdirTemp("", "engine-example-")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	repo := filepath.Join(tmp, "app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		log.Fatal(err)
	}
	src := "package main\n\nfunc needle() {}\n"
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte(src), 0o644); err != nil {
		log.Fatal(err)
	}

	eng, err := engine.Open(engine.Options{
		IndexDir: filepath.Join(tmp, "index"),
		Repos:    []engine.Repo{{Name: "acme/app", Path: repo}},
	})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	if err := eng.Index(ctx); err != nil {
		log.Fatal(err)
	}
	matches, err := eng.Search(ctx, engine.SearchRequest{Query: "needle"})
	if err != nil {
		log.Fatal(err)
	}
	for _, m := range matches {
		fmt.Printf("%s %s:%d: %s\n", m.Repo, m.File, m.Line, m.Text)
	}
	// Output: acme/app main.go:3: func needle() {}
}
