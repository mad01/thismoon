package semantic

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
)

// otherHash is a well-formed SHA-256 no test file hashes to.
const otherHash = "1111111111111111111111111111111111111111111111111111111111111111"

// pinnedEmbedder returns a docs-style embedder for srv's model with pin set
// and its hash cache in a temp dir.
func pinnedEmbedder(t *testing.T, srv *pintest.Server, pin string) *OllamaEmbedder {
	t.Helper()
	emb := NewOllamaEmbedder(srv.URL, pintest.Model, pintest.Dim)
	emb.pin = modelPin{sha256: pin, cachePath: filepath.Join(t.TempDir(), modelFileCacheName)}
	return emb
}

// remoteEndpoint points emb at a host that is not this machine, while its
// requests still reach srv, so /api/show answers as a remote Ollama would.
func remoteEndpoint(emb *OllamaEmbedder, srv *pintest.Server) {
	addr := strings.TrimPrefix(srv.URL, "http://")
	emb.Endpoint = "http://ollama.example:11434"
	emb.HTTPClient = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
}

// embedSurfaces are the three calls the pin gate covers.
var embedSurfaces = map[string]func(context.Context, *OllamaEmbedder) error{
	"Embed": func(ctx context.Context, o *OllamaEmbedder) error {
		_, err := o.Embed(ctx, []string{"a doc"})
		return err
	},
	"EmbedQuery": func(ctx context.Context, o *OllamaEmbedder) error {
		_, err := o.EmbedQuery(ctx, "a question")
		return err
	},
	"Unload": func(ctx context.Context, o *OllamaEmbedder) error { return o.Unload(ctx) },
}

// TestPinMatchSendsEmbed pins the pass: the file Ollama names hashes to the
// pin, so every surface sends its request, and CheckModel passes.
func TestPinMatchSendsEmbed(t *testing.T) {
	srv := pintest.New(t)
	emb := pinnedEmbedder(t, srv, srv.SHA256)
	if err := emb.CheckModel(context.Background()); err != nil {
		t.Fatalf("CheckModel = %v, want a match", err)
	}
	for name, call := range embedSurfaces {
		if err := call(context.Background(), emb); err != nil {
			t.Errorf("%s = %v, want it sent", name, err)
		}
	}
	if got := srv.Embeds(); got != len(embedSurfaces) {
		t.Errorf("embed requests = %d, want %d", got, len(embedSurfaces))
	}
	c := emb.CheckModelFile(context.Background(), false)
	if c.State != PinMatch || c.Seen != srv.SHA256 || c.SeenBy != SeenByHash {
		t.Errorf("check = %+v, want a hashed match", c)
	}
}

// TestPinRefusalsSendNoEmbed covers every way a pinned check refuses: each
// fails CheckModel and all three surfaces with a *PinError naming the
// cause, and not one /api/embed request goes out.
func TestPinRefusalsSendNoEmbed(t *testing.T) {
	tests := []struct {
		name string
		// arrange returns the pin to set; it may change srv and emb.
		arrange   func(t *testing.T, srv *pintest.Server, emb *OllamaEmbedder) string
		wantState string
		want      string
	}{
		{
			name: "name names another file",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				return otherHash
			},
			wantState: PinMismatch,
			want:      "Ollama serves " + pintest.Model + " from file sha256 ",
		},
		{
			name: "bytes do not match the name",
			arrange: func(t *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				// A file named for the pin whose bytes are something else.
				path := filepath.Join(filepath.Dir(srv.BlobPath), "sha256-"+otherHash)
				if err := os.WriteFile(path, []byte("tampered\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				srv.SetModelfile(pintest.Modelfile(path))
				return otherHash
			},
			wantState: PinMismatch,
			want:      "hashes to ",
		},
		{
			name: "remote Ollama",
			arrange: func(_ *testing.T, srv *pintest.Server, emb *OllamaEmbedder) string {
				remoteEndpoint(emb, srv)
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "a pin needs Ollama on this machine (http://ollama.example:11434)",
		},
		{
			name: "file gone",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				srv.SetModelfile(pintest.Modelfile(
					filepath.Join(
						filepath.Dir(srv.BlobPath),
						"missing",
						filepath.Base(srv.BlobPath),
					),
				))
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "cannot read the model file here",
		},
		{
			name: "model not in Ollama",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				srv.SetShowStatus(http.StatusNotFound)
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "model " + pintest.Model + " is not in Ollama; load the pinned file",
		},
		{
			name: "Ollama answers an error",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				srv.SetShowStatus(http.StatusInternalServerError)
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "cannot ask Ollama at ",
		},
		{
			name: "Ollama down",
			arrange: func(t *testing.T, srv *pintest.Server, emb *OllamaEmbedder) string {
				emb.Endpoint = closedURL(t)
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "cannot ask Ollama at ",
		},
		{
			name: "a projector as a second FROM",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				srv.SetModelfile(pintest.Modelfile(srv.BlobPath) + "FROM " + srv.BlobPath + "\n")
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      pintest.Model + " loads more than one weight file",
		},
		{
			name: "an adapter",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				srv.SetModelfile(
					pintest.Modelfile(srv.BlobPath) + "ADAPTER /x/sha256-" + otherHash + "\n",
				)
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "loads more than one weight file",
		},
		{
			name: "a file name that is no blob",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				srv.SetModelfile(
					pintest.Modelfile(filepath.Join(filepath.Dir(srv.BlobPath), "model.gguf")),
				)
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "Ollama names no single GGUF file for " + pintest.Model,
		},
		{
			name: "a relative path",
			arrange: func(_ *testing.T, srv *pintest.Server, _ *OllamaEmbedder) string {
				srv.SetModelfile(pintest.Modelfile("blobs/sha256-" + srv.SHA256))
				return srv.SHA256
			},
			wantState: PinUnchecked,
			want:      "Ollama names no single GGUF file",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := pintest.New(t)
			emb := pinnedEmbedder(t, srv, "")
			emb.pin.sha256 = tt.arrange(t, srv, emb)

			c := emb.CheckModelFile(context.Background(), true)
			if c.State != tt.wantState || !strings.Contains(c.Detail, tt.want) {
				t.Errorf("check = %+v, want state %s with %q", c, tt.wantState, tt.want)
			}
			assertPinError(t, "CheckModel", emb.CheckModel(context.Background()), tt.want)
			for name, call := range embedSurfaces {
				assertPinError(t, name, call(context.Background(), emb), tt.want)
			}
			if got := srv.Embeds(); got != 0 {
				t.Errorf("embed requests = %d after a refused check, want 0", got)
			}
		})
	}
}

// assertPinError fails unless err is a *PinError whose text carries want,
// the prefix and the doctor hint.
func assertPinError(t *testing.T, surface string, err error, want string) {
	t.Helper()
	var pinErr *PinError
	if !errors.As(err, &pinErr) {
		t.Errorf("%s = %v, want a *PinError", surface, err)
		return
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "docs model pin: ") || !strings.Contains(msg, want) ||
		!strings.HasSuffix(msg, pinDoctorHint) {
		t.Errorf("%s error = %q, want the prefix, %q and the doctor hint", surface, msg, want)
	}
}

// closedURL returns the URL of a server that is no longer listening.
func closedURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := "http://" + l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return u
}

// TestForgedFromNeverMatches is the forge the parse exists to stop: the
// pinned file is on disk, while the model name loads another file whose
// template carries a FROM line naming the pinned one. The check must never
// read the forged line as the model's file.
func TestForgedFromNeverMatches(t *testing.T) {
	srv := pintest.New(t)
	blobs := filepath.Dir(srv.BlobPath)
	otherPath, _ := pintest.WriteBlob(t, blobs, []byte("another model\n"))
	forged := "FROM " + srv.BlobPath
	modelfiles := map[string]string{
		"in a triple-quoted template": pintest.Modelfile(otherPath) +
			"TEMPLATE \"\"\"{{ .Prompt }}\n" + forged + "\n\"\"\"\n",
		"after a quote that closes early": pintest.Modelfile(otherPath) +
			"TEMPLATE \"\"\"say \"\"\" then\n" + forged + "\n\"\"\"\n",
		"indented in a system prompt": pintest.Modelfile(otherPath) +
			"SYSTEM \"line one\n   " + forged + "\"\n",
		"in a license": pintest.Modelfile(
			otherPath,
		) + "LICENSE \"terms\n" + forged + "\n\"\n",
		"with carriage returns": strings.ReplaceAll(
			pintest.Modelfile(otherPath)+"TEMPLATE \"a\n"+forged+"\"\n",
			"\n",
			"\r\n",
		),
		"before the real FROM": "# header\n\nTEMPLATE \"x\n" + forged + "\n\"\nFROM " + otherPath + "\n",
	}
	for name, text := range modelfiles {
		t.Run(name, func(t *testing.T) {
			srv.SetModelfile(text)
			emb := pinnedEmbedder(t, srv, srv.SHA256)
			c := emb.CheckModelFile(context.Background(), true)
			if c.State == PinMatch || c.Err() == nil {
				t.Fatalf("check = %+v, want a refusal: the forged line names the pinned file", c)
			}
			if _, err := emb.Embed(context.Background(), []string{"x"}); err == nil {
				t.Error("Embed went ahead under a forged FROM")
			}
		})
	}
	if srv.Embeds() != 0 {
		t.Errorf("embed requests = %d, want 0", srv.Embeds())
	}
}

// TestModelfileWeightPath pins the parse on Ollama-shaped text: the real
// shapes give the FROM path, and anything that names a second weight file,
// or does not open with an upper-case FROM, is refused. A lowercase "From"
// in a prompt is prose, not a command Ollama writes, so it is let through.
func TestModelfileWeightPath(t *testing.T) {
	const path = "/Users/acme/.ollama/models/blobs/sha256-" + otherHash
	header := "# Modelfile generated by \"ollama show\"\n# FROM acme:1\n\n"
	tests := []struct {
		name, text string
		want       string
		wantErr    error
	}{
		{"embedding model", header + "FROM " + path + "\nTEMPLATE {{ .Prompt }}\n", path, nil},
		{
			"chat model with a long template",
			header + "FROM " + path + "\nTEMPLATE \"\"\"<|system|>\n{{ .System }}\n\"\"\"\n" +
				"PARAMETER stop <|eot_id|>\nLICENSE \"terms\nFOR ANY USE\n\"\n",
			path, nil,
		},
		{
			"a path with a space",
			header + "FROM /Users/a b/blobs/sha256-x\n",
			"/Users/a b/blobs/sha256-x",
			nil,
		},
		{
			"prose that starts with From",
			header + "FROM " + path + "\nSYSTEM \"\nFrom now on, answer.\n\"\n",
			path,
			nil,
		},
		{"no FROM", header + "TEMPLATE x\n", "", errNoWeightFile},
		// Ollama prints FROM in upper case, so a lowercase first command is
		// not one it wrote.
		{"lowercase from", header + "from " + path + "\n", "", errNoWeightFile},
		{"header only", header, "", errNoWeightFile},
		{"FROM with no path", header + "FROM\n", "", errNoWeightFile},
		{
			"FROM after another command",
			header + "TEMPLATE x\nFROM " + path + "\n",
			"",
			errNoWeightFile,
		},
		{"second FROM", header + "FROM " + path + "\nFROM " + path + "\n", "", errManyWeights},
		{"ADAPTER", header + "FROM " + path + "\nADAPTER " + path + "\n", "", errManyWeights},
		{"DRAFT", header + "FROM " + path + "\nDRAFT " + path + "\n", "", errManyWeights},
		{
			"tab-indented FROM",
			header + "FROM " + path + "\n\tFROM " + path + "\n",
			"",
			errManyWeights,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := modelfileWeightPath(tt.text)
			if !errors.Is(err, tt.wantErr) || got != tt.want {
				t.Errorf("modelfileWeightPath = %q, %v; want %q, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// TestBlobDigest accepts the dash spelling Ollama writes today and the
// colon spelling of older stores, and nothing looser.
func TestBlobDigest(t *testing.T) {
	tests := []struct {
		path   string
		want   string
		wantOK bool
	}{
		{"/m/blobs/sha256-" + otherHash, otherHash, true},
		{"/m/blobs/sha256:" + otherHash, otherHash, true},
		{"m/blobs/sha256-" + otherHash, "", false},
		{"/m/blobs/sha256-" + strings.ToUpper(DefaultDocsModelSHA256), "", false},
		{"/m/blobs/sha256-" + otherHash[:63], "", false},
		{"/m/blobs/sha512-" + otherHash, "", false},
		{"/m/blobs/model.gguf", "", false},
	}
	for _, tt := range tests {
		got, ok := blobDigest(tt.path)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("blobDigest(%q) = %q, %v; want %q, %v", tt.path, got, ok, tt.want, tt.wantOK)
		}
	}
}

// TestPinColonSpellingMatches pins that a blob named in the older
// "sha256:" form passes a check end to end.
func TestPinColonSpellingMatches(t *testing.T) {
	srv := pintest.New(t)
	colon := filepath.Join(filepath.Dir(srv.BlobPath), "sha256:"+srv.SHA256)
	if err := os.Rename(srv.BlobPath, colon); err != nil {
		t.Fatal(err)
	}
	srv.SetModelfile(pintest.Modelfile(colon))
	if c := pinnedEmbedder(t, srv, srv.SHA256).CheckModelFile(context.Background(), true); c.State != PinMatch {
		t.Errorf("check = %+v, want a match", c)
	}
}

// TestPinCacheKeysOnPathSizeAndMtime pins the hash cache: a check that is
// not fresh trusts an entry for the same path, size and modification time,
// a fresh one reads the file whatever the entry says, and a changed size or
// time sends either back to the file.
func TestPinCacheKeysOnPathSizeAndMtime(t *testing.T) {
	srv := pintest.New(t)
	// The file is named for the pin, but its bytes hash to something else;
	// only a cache entry claiming the pin can make it match.
	named := filepath.Join(filepath.Dir(srv.BlobPath), "sha256-"+otherHash)
	if err := os.WriteFile(named, []byte("not the pinned bytes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.SetModelfile(pintest.Modelfile(named))
	srv.SetLayers(t, pintest.WeightLayer(otherHash))
	emb := pinnedEmbedder(t, srv, otherHash)
	real, info, err := regularFile(named)
	if err != nil {
		t.Fatal(err)
	}
	plant := func() {
		t.Helper()
		err := writeModelFileCache(emb.pin.cachePath, modelFileCache{
			Path: real, Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), SHA256: otherHash,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()

	plant()
	if c := emb.CheckModelFile(ctx, false); c.State != PinMatch {
		t.Errorf("cached check = %+v, want the entry trusted", c)
	}
	plant()
	if c := emb.CheckModelFile(ctx, true); c.State != PinMismatch {
		t.Errorf("fresh check = %+v, want the file read and a mismatch", c)
	}
	plant()
	later := info.ModTime().Add(time.Minute)
	if err := os.Chtimes(named, later, later); err != nil {
		t.Fatal(err)
	}
	if c := emb.CheckModelFile(ctx, false); c.State != PinMismatch {
		t.Errorf("check after a new mtime = %+v, want the file read again", c)
	}
	plant()
	if err := os.WriteFile(named, []byte("longer, still not the pinned bytes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(named, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if c := emb.CheckModelFile(ctx, false); c.State != PinMismatch {
		t.Errorf("check after a new size = %+v, want the file read again", c)
	}
}

// TestPinCacheFile pins what a hash leaves on disk: one entry for the
// resolved path, readable by the owner only.
func TestPinCacheFile(t *testing.T) {
	srv := pintest.New(t)
	emb := pinnedEmbedder(t, srv, srv.SHA256)
	if c := emb.CheckModelFile(context.Background(), true); c.State != PinMatch {
		t.Fatalf("check = %+v, want a match", c)
	}
	info, err := os.Stat(emb.pin.cachePath)
	if err != nil {
		t.Fatalf("cache file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("cache mode = %o, want 600", mode)
	}
	data, err := os.ReadFile(emb.pin.cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var c modelFileCache
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatalf("decode cache: %v", err)
	}
	real, err := filepath.EvalSymlinks(srv.BlobPath)
	if err != nil {
		t.Fatal(err)
	}
	if c.Path != real || c.SHA256 != srv.SHA256 || c.Size == 0 || c.MtimeNS == 0 ||
		c.HashedAt.IsZero() {
		t.Errorf("cache = %+v, want path %s and the file's hash, size, mtime and time", c, real)
	}
}

// TestPinResolvesSymlinks pins how a blob that is a link is read: the file
// it reaches is hashed, the cache is keyed by that file, so a link moved to
// another file of the same size and time is hashed again, and a link to
// nothing or to a folder is refused.
func TestPinResolvesSymlinks(t *testing.T) {
	srv := pintest.New(t)
	elsewhere := t.TempDir()
	target := filepath.Join(elsewhere, "weights.gguf")
	content, err := os.ReadFile(srv.BlobPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, content, 0o644); err != nil {
		t.Fatal(err)
	}
	link := srv.BlobPath
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	emb := pinnedEmbedder(t, srv, srv.SHA256)
	ctx := context.Background()
	if c := emb.CheckModelFile(ctx, true); c.State != PinMatch {
		t.Fatalf("check through a link = %+v, want a match", c)
	}

	// Same size and time, other bytes, reached by moving the link.
	swapped := filepath.Join(elsewhere, "other.gguf")
	other := []byte(strings.Repeat("x", len(content)))
	if err := os.WriteFile(swapped, other, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(swapped, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	relink(t, swapped, link)
	if c := emb.CheckModelFile(ctx, false); c.State != PinMismatch {
		t.Errorf("check after the link moved = %+v, want the new file hashed", c)
	}

	relink(t, filepath.Join(elsewhere, "gone.gguf"), link)
	if c := emb.CheckModelFile(ctx, false); c.State != PinUnchecked ||
		!strings.Contains(c.Detail, "cannot read the model file here") {
		t.Errorf("check through a dangling link = %+v, want unchecked", c)
	}
	relink(t, elsewhere, link)
	if c := emb.CheckModelFile(ctx, false); c.State != PinUnchecked ||
		!strings.Contains(c.Detail, "is not a regular file") {
		t.Errorf("check through a link to a folder = %+v, want unchecked", c)
	}
}

// relink points the symlink at link to target.
func relink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// TestNoPinNoShowOnEmbedPath pins that an embedder with no pin sends its
// request alone: no /api/show on the embed path.
func TestNoPinNoShowOnEmbedPath(t *testing.T) {
	srv := pintest.New(t)
	emb := NewOllamaEmbedder(srv.URL, pintest.Model, pintest.Dim)
	for name, call := range embedSurfaces {
		if err := call(context.Background(), emb); err != nil {
			t.Errorf("%s = %v", name, err)
		}
	}
	if srv.Shows() != 0 || srv.Embeds() != len(embedSurfaces) {
		t.Errorf(
			"shows %d, embeds %d; want 0 and %d",
			srv.Shows(),
			srv.Embeds(),
			len(embedSurfaces),
		)
	}
}

// TestCheckModelFileOff pins the check with no pin: the name's digest, not
// hashed, and why it is missing when Ollama names no file.
func TestCheckModelFileOff(t *testing.T) {
	srv := pintest.New(t)
	emb := NewOllamaEmbedder(srv.URL, pintest.Model, pintest.Dim)
	c := emb.CheckModelFile(context.Background(), false)
	want := ModelCheck{Seen: srv.SHA256, SeenBy: SeenByName, State: PinOff}
	if c != want || c.Err() != nil {
		t.Errorf("check = %+v, want %+v and no error", c, want)
	}
	srv.SetShowStatus(http.StatusNotFound)
	c = emb.CheckModelFile(context.Background(), false)
	if c.State != PinOff || c.Seen != "" || !strings.Contains(c.Detail, "is not in Ollama") ||
		c.Err() != nil {
		t.Errorf("check = %+v, want off with the reason and no error", c)
	}
}

// TestNewDocsEmbedderWiresPin pins that the config's pin reaches the docs
// embedder, with its cache in the docs index directory, and that the code
// embedder never carries one.
func TestNewDocsEmbedderWiresPin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := docsPinConfig("http://localhost:11434", otherHash)
	emb := NewDocsEmbedder(cfg)
	dir, err := DefaultDocsIndexDir()
	if err != nil {
		t.Fatal(err)
	}
	if emb.ModelPin() != otherHash || emb.pin.cachePath != filepath.Join(dir, modelFileCacheName) {
		t.Errorf("pin = %+v, want %s cached in %s", emb.pin, otherHash, dir)
	}
	if got := emb.DocsModel(); got.SHA256 != otherHash || got.Name != DefaultDocsModel {
		t.Errorf("DocsModel = %+v", got)
	}
	if NewOllamaEmbedder("", "", 0).ModelPin() != "" || NewDocsEmbedder(nil).ModelPin() != "" {
		t.Error("an embedder with no pin configured carries one")
	}
}

// docsPinConfig is a config whose docs embedder talks to url under pin.
func docsPinConfig(url, pin string) *config.Config {
	cfg := &config.Config{}
	cfg.Semantic.OllamaURL = url
	cfg.Semantic.Docs.ModelSHA256 = pin
	return cfg
}

// TestStoreStampsPin pins the stamp: a store keeps the pin it was built
// under across a save and a load, and counts as built for that pin only.
func TestStoreStampsPin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.gob")
	if err := newModelStore("m1", 8, otherHash).Save(path); err != nil {
		t.Fatal(err)
	}
	s, err := LoadStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.ModelSHA256() != otherHash {
		t.Errorf("ModelSHA256 = %q after a load, want %q", s.ModelSHA256(), otherHash)
	}
	for _, tt := range []struct {
		sha  string
		want bool
	}{{otherHash, true}, {"", false}, {DefaultDocsModelSHA256, false}} {
		if got := s.builtWith("m1", 8, tt.sha); got != tt.want {
			t.Errorf("builtWith(pin %q) = %v, want %v", tt.sha, got, tt.want)
		}
	}
	if newModelStore("m1", 8, "").builtWith("m1", 8, otherHash) {
		t.Error("a store built with no pin counts as built under one")
	}
}

// TestFirstPinRebuildsStores pins the first pin on an index built without
// one: search leaves the old store out, and the next build embeds every
// file again and stamps the pin.
func TestFirstPinRebuildsStores(t *testing.T) {
	repo := docsRepo(t, "acme/standards", map[string]string{
		"a.md": "# A\n\nOne.\n",
		"b.md": "# B\n\nTwo.\n",
	})
	sources := []config.DocsSource{{Repo: "acme/standards", Paths: []string{"."}}}
	dir := t.TempDir()
	emb := newFakeEmbedder(8)
	buildDocs(t, dir, "m1", emb, sources, []finder.Repo{repo}, nil)
	search := func() DocsResult {
		t.Helper()
		res, err := SearchDocs(context.Background(), DocsQuery{
			Dir: dir, Model: "m1", ModelSHA256: otherHash, Embedder: emb, Sources: sources, Query: "one",
		})
		if err != nil {
			t.Fatalf("SearchDocs: %v", err)
		}
		return res
	}
	if res := search(); res.Built != 0 || len(res.Stale) != 1 {
		t.Fatalf("search under a new pin = built %d stale %v, want the unpinned store left out",
			res.Built, res.Stale)
	}

	ix := &DocsIndexer{Dir: dir, Model: "m1", ModelSHA256: otherHash, Embedder: emb}
	report, err := BuildDocs(context.Background(), DocsBuild{
		Indexer: ix, Sources: sources, Repos: []finder.Repo{repo},
	})
	if err != nil {
		t.Fatalf("BuildDocs: %v", err)
	}
	if got := report.Sources[0].Stats.FilesEmbedded; got != 2 {
		t.Errorf("files embedded under the first pin = %d, want both again", got)
	}
	status := DocsStatus(dir, DocsModel{Name: "m1", Dim: 8, SHA256: otherHash}, sources)
	if !status[0].Built || status[0].ModelSHA256 != otherHash {
		t.Errorf("status = %+v, want built and stamped with the pin", status[0])
	}
	if res := search(); res.Built != 1 || len(res.Files) == 0 {
		t.Errorf("search after the rebuild = built %d, %d files; want the store searched",
			res.Built, len(res.Files))
	}
}

// pinFailingEmbedder embeds normally until fail is set, then refuses the
// way a pin check that flipped mid-build does.
type pinFailingEmbedder struct {
	*fakeEmbedder
	calls, failFrom int
}

func (p *pinFailingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	p.calls++
	if p.calls >= p.failFrom {
		return nil, &PinError{Detail: "file /x hashes to y, the pin is z"}
	}
	return p.fakeEmbedder.Embed(ctx, texts)
}

// TestBuildDocsStopsOnPinError pins a pin check that fails partway: the
// run ends with the pin error, the source's store is not written, and no
// later source is tried.
func TestBuildDocsStopsOnPinError(t *testing.T) {
	sources, repos := twoSources(t)
	dir := t.TempDir()
	emb := &pinFailingEmbedder{fakeEmbedder: newFakeEmbedder(8), failFrom: 2}
	ix := &DocsIndexer{Dir: dir, Model: "m1", ModelSHA256: otherHash, Embedder: emb}
	report, err := BuildDocs(
		context.Background(),
		DocsBuild{Indexer: ix, Sources: sources, Repos: repos},
	)
	var pinErr *PinError
	if !errors.As(err, &pinErr) ||
		!strings.HasPrefix(err.Error(), "embedding backend not ready: docs model pin: ") {
		t.Fatalf("BuildDocs = %v, want the pin error ending the run", err)
	}
	if len(report.Sources) != 0 || emb.calls != 2 {
		t.Errorf(
			"sources reported %d, embed calls %d; want none reported and no call after the refusal",
			len(report.Sources),
			emb.calls,
		)
	}
	for _, src := range sources {
		if got := storedFiles(t, dir, src.Repo); got != nil {
			t.Errorf("store of %s = %v, want none written", src.Repo, got)
		}
	}
}

// TestBuildDocsChecksPinFirst pins a pinned run with nothing to embed: the
// check runs once, before anything else, and its failure ends the run with
// every store as it was, a store of a dropped source included, whether or
// not any source resolves. A run that passes it embeds nothing and does not
// count as having reached the backend.
func TestBuildDocsChecksPinFirst(t *testing.T) {
	sources, repos := twoSources(t)
	dir := t.TempDir()
	emb := &pinFailingEmbedder{fakeEmbedder: newFakeEmbedder(8), failFrom: 1 << 30}
	checks, refuse := 0, false
	build := func(sources []config.DocsSource) (*DocsIndexer, error) {
		t.Helper()
		ix := &DocsIndexer{
			Dir: dir, Model: "m1", ModelSHA256: otherHash, Embedder: emb,
			Prepare: func(context.Context) error {
				checks++
				if refuse {
					return &PinError{Detail: "file /x hashes to y, the pin is z"}
				}
				return nil
			},
		}
		_, err := BuildDocs(
			context.Background(),
			DocsBuild{Indexer: ix, Sources: sources, Repos: repos},
		)
		return ix, err
	}
	if _, err := build(sources); err != nil {
		t.Fatalf("first build: %v", err)
	}
	checks, emb.calls = 0, 0
	ix, err := build(sources)
	if err != nil || checks != 1 || emb.calls != 0 || ix.Embedded() {
		t.Errorf("up-to-date run = %v, %d checks, %d embeds, embedded %v; want one check alone",
			err, checks, emb.calls, ix.Embedded())
	}
	if err := newModelStore("m1", 8, otherHash).Save(docsStorePath(dir, "acme/dropped")); err != nil {
		t.Fatal(err)
	}
	before := storeBytes(t, dir)

	refuse = true
	for name, srcs := range map[string][]config.DocsSource{
		"up-to-date stores":  sources,
		"no source resolves": {{Repo: "acme/missing", Paths: []string{"."}}},
	} {
		checks = 0
		_, err := build(srcs)
		var pinErr *PinError
		if !errors.As(err, &pinErr) || checks != 1 {
			t.Errorf(
				"%s: BuildDocs = %v after %d checks, want the pin error after one",
				name,
				err,
				checks,
			)
		}
		if got := storeBytes(t, dir); !maps.Equal(got, before) {
			t.Errorf("%s: stores after a refused check = %v, want %v as they were",
				name, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(before)))
		}
	}
	if emb.calls != 0 {
		t.Errorf("embed calls = %d, want none", emb.calls)
	}
}

// storeBytes maps each file in dir to its bytes.
func storeBytes(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string, len(entries))
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(data)
	}
	return files
}

// TestIsLoopbackURL covers the local test on the Ollama URL.
func TestIsLoopbackURL(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"http://localhost:11434":      true,
		"http://LOCALHOST:11434":      true,
		"http://127.0.0.1:11434":      true,
		"http://127.8.0.1:11434":      true,
		"http://[::1]:11434":          true,
		"http://192.168.1.5:11434":    false,
		"http://ollama.example:11434": false,
		"http://localhost.example":    false,
		"://bad":                      false,
	} {
		if got := isLoopbackURL(endpoint); got != want {
			t.Errorf("isLoopbackURL(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

// TestSemanticDocNamesPublishedHash ties DefaultDocsModelSHA256 to the docs
// page that tells a reader how to load the file, so the two move together.
func TestSemanticDocNamesPublishedHash(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "semantic.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), DefaultDocsModelSHA256) {
		t.Errorf("docs/semantic.md does not name DefaultDocsModelSHA256 %s", DefaultDocsModelSHA256)
	}
	if PublishedNote(DefaultDocsModelSHA256) == "" || PublishedNote(otherHash) != "" {
		t.Error("PublishedNote does not single out the published hash")
	}
}
