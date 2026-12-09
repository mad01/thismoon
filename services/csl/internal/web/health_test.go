package web

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
)

// TestGitHealthReportsAFailedRefresh pins that a background refresh that
// cannot save its snapshot comes back as an error, once, instead of leaving
// the page polling "computing" while each poll starts a new sweep.
func TestGitHealthReportsAFailedRefresh(t *testing.T) {
	// A state root that is a regular file makes the snapshot save fail.
	blocker := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", blocker)

	svc, err := NewService(&config.Config{Dirs: []string{t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}

	if err := waitHealthErr(t, svc); !strings.Contains(err.Error(), "save snapshot") {
		t.Errorf("GitHealth error = %q, want the failed snapshot save", err)
	}

	// Reported once: the next call starts a new refresh.
	res, err := svc.GitHealth(context.Background())
	if err != nil || !res.Computing {
		t.Errorf("GitHealth after the reported failure = %+v, %v; want computing, nil", res, err)
	}
	// The retry fails the same way; waiting for it also keeps its sweep from
	// outliving the test's environment.
	if err := waitHealthErr(t, svc); !strings.Contains(err.Error(), "save snapshot") {
		t.Errorf("GitHealth error after the retry = %q, want the failed snapshot save", err)
	}
}

// waitHealthErr polls svc.GitHealth until it returns an error and returns
// it, failing the test when it is still computing after 5 seconds.
func waitHealthErr(t *testing.T, svc *Service) error {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := svc.GitHealth(context.Background())
		if err != nil {
			return err
		}
		if !res.Computing {
			t.Fatalf("GitHealth = %+v with no snapshot saved, want computing or an error", res)
		}
		if time.Now().After(deadline) {
			t.Fatal("GitHealth still computing 5s after a refresh that cannot save")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
