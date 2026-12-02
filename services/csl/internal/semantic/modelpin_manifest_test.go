package semantic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/semantic/pintest"
)

// The layer types the manifest tests put next to a model layer.
const (
	projectorType = "application/vnd.ollama.image.projector"
	adapterType   = "application/vnd.ollama.image.adapter"
	draftType     = "application/vnd.ollama.image.draft"
	tensorType    = "application/vnd.ollama.image.tensor"
	licenseType   = "application/vnd.ollama.image.license"
)

// TestParseOllamaName pins the split Ollama 0.40.19 makes of a model name,
// and the names a pin refuses: cloud names, digest references and names
// with a part Ollama would not accept.
func TestParseOllamaName(t *testing.T) {
	ok := []struct {
		in   string
		want ollamaName
	}{
		{"acme-embed:0.1b", ollamaName{"registry.ollama.ai", "library", "acme-embed", "0.1b"}},
		{"acme-embed", ollamaName{"registry.ollama.ai", "library", "acme-embed", "latest"}},
		{" acme-embed:0.1b ", ollamaName{"registry.ollama.ai", "library", "acme-embed", "0.1b"}},
		{"acme/embed:v1", ollamaName{"registry.ollama.ai", "acme", "embed", "v1"}},
		{
			"ollama.com/library/acme-embed:v1",
			ollamaName{"ollama.com", "library", "acme-embed", "v1"},
		},
		{
			"registry.example:5000/acme/embed:v1",
			ollamaName{"registry.example:5000", "acme", "embed", "v1"},
		},
		{
			"https://registry.example/acme/embed",
			ollamaName{"registry.example", "acme", "embed", "latest"},
		},
		{
			"acme-embed:0.1b:local",
			ollamaName{"registry.ollama.ai", "library", "acme-embed", "0.1b"},
		},
		{"acme-embed:0123456789abcdef", ollamaName{
			"registry.ollama.ai", "library", "acme-embed", "0123456789abcdef",
		}},
	}
	for _, tt := range ok {
		got, err := parseOllamaName(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("parseOllamaName(%q) = %+v, %v; want %+v", tt.in, got, err, tt.want)
		}
	}
	refused := map[string]string{
		"acme-embed:0.1b:cloud":                  "is an Ollama cloud model",
		"acme-embed:0.1b-cloud":                  "is an Ollama cloud model",
		"acme-embed:CLOUD":                       "is an Ollama cloud model",
		"sha256-" + otherHash:                    "names a blob by digest",
		"sha256:" + otherHash:                    "names a blob by digest",
		"0123456789ab":                           "names a blob by digest",
		"llamacpp:0123456789ab":                  "names a blob by digest",
		"library/0123456789abcdef":               "names a blob by digest",
		"ollama.com/library/0123456789ab:latest": "names a blob by digest",
		"a/b/c/d":                                "is not a model name csl can resolve",
		"../acme":                                "is not a model name csl can resolve",
		".hidden":                                "is not a model name csl can resolve",
		"/acme":                                  "is not a model name csl can resolve",
	}
	for in, want := range refused {
		if got, err := parseOllamaName(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parseOllamaName(%q) = %+v, %v; want an error with %q", in, got, err, want)
		}
	}
}

// TestParseOllamaNameEmptyTag pins the decision on a name that ends in a
// colon: csl refuses it, and does not read "acme:" as "acme:latest",
// because Ollama 0.40.19 refuses it too. Its ParseNameBare cuts the tag
// with cutPromised, which turns an empty part into "!MISSING!"; Merge keeps
// that over the default tag, IsValid fails it, and /api/show and /api/embed
// answer an error (types/model/name.go, parseAndValidateModelRef in
// server/model_resolver.go).
func TestParseOllamaNameEmptyTag(t *testing.T) {
	for _, name := range []string{"acme:", " acme: ", "acme/embed:", "registry.example:5000/a/b:"} {
		got, err := parseOllamaName(name)
		if err == nil || !strings.Contains(err.Error(), "is not a model name csl can resolve") {
			t.Errorf("parseOllamaName(%q) = %+v, %v; want it refused", name, got, err)
		}
	}
}

// TestCheckWeightLayers pins the layer rule on its own: one model layer,
// the pinned blob, beside inert layers only.
func TestCheckWeightLayers(t *testing.T) {
	const pin = DefaultDocsModelSHA256
	pinned := manifestLayer{MediaType: mediaTypeModelLayer, Digest: "sha256:" + pin}
	other := manifestLayer{MediaType: mediaTypeModelLayer, Digest: "sha256:" + otherHash}
	tests := []struct {
		name   string
		layers []manifestLayer
		want   string // "" passes
	}{
		{"one model layer", []manifestLayer{pinned}, ""},
		{"with text layers", []manifestLayer{
			pinned,
			{MediaType: "application/vnd.ollama.image.template", Digest: "sha256:x"},
			{MediaType: licenseType, Digest: "sha256:y"},
			{MediaType: "application/vnd.ollama.image.params", Digest: "sha256:z"},
		}, ""},
		{"with the manifest references of a legacy anchor", []manifestLayer{
			pinned,
			{MediaType: mediaTypeManifest, Digest: "sha256:" + otherHash},
			{MediaType: mediaTypeManifestList, Digest: "sha256:" + otherHash},
		}, ""},
		{"two model layers", []manifestLayer{pinned, other}, "holds 2 model layers"},
		{"the pinned layer twice", []manifestLayer{pinned, pinned}, "holds 2 model layers"},
		{"a shard before the pinned layer", []manifestLayer{other, pinned}, "holds 2 model layers"},
		{"no model layer", []manifestLayer{{MediaType: licenseType}}, "holds 0 model layers"},
		{"another model", []manifestLayer{other}, "not the pinned file"},
		{"an uppercase digest", []manifestLayer{
			{MediaType: mediaTypeModelLayer, Digest: "sha256:" + strings.ToUpper(pin)},
		}, "not the pinned file"},
		{
			"a projector",
			[]manifestLayer{pinned, {MediaType: projectorType}},
			"holds a " + projectorType,
		},
		{"an adapter", []manifestLayer{pinned, {MediaType: adapterType}}, "holds a " + adapterType},
		{"a draft", []manifestLayer{pinned, {MediaType: draftType}}, "holds a " + draftType},
		{"a tensor", []manifestLayer{pinned, {MediaType: tensorType}}, "holds a " + tensorType},
		{"an unknown type", []manifestLayer{
			pinned, {MediaType: "application/vnd.ollama.image.future"},
		}, newerOllamaNote},
		{"an embed layer", []manifestLayer{
			pinned, {MediaType: "application/vnd.ollama.image.embed"},
		}, newerOllamaNote},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkWeightLayers(tt.layers, pin)
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("checkWeightLayers = %v, want a pass", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("checkWeightLayers = %v, want an error with %q", err, tt.want)
			}
		})
	}
}

// TestPinManifestRefusals covers each way the manifests refuse a file that
// hashes to the pin. Weights a manifest lists beside or instead of the
// pinned file are a definite finding, a mismatch; what csl cannot read or
// place is unchecked. Either way the detail names the cause, every embed
// surface refuses, and no /api/embed request goes out.
func TestPinManifestRefusals(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, srv *pintest.Server)
		want    string
		state   string
	}{
		{
			name: "a second model layer",
			arrange: func(t *testing.T, srv *pintest.Server) {
				_, shard := pintest.WriteBlob(
					t,
					filepath.Join(srv.Models, "blobs"),
					[]byte("shard\n"),
				)
				srv.SetLayers(t, pintest.WeightLayer(srv.SHA256), pintest.WeightLayer(shard))
			},
			want:  "holds 2 model layers",
			state: PinMismatch,
		},
		{
			name: "a projector layer",
			arrange: func(t *testing.T, srv *pintest.Server) {
				srv.SetLayers(t, pintest.WeightLayer(srv.SHA256),
					pintest.Layer{MediaType: projectorType, Digest: "sha256:" + otherHash})
			},
			want:  "holds a " + projectorType + " layer",
			state: PinMismatch,
		},
		{
			name: "an adapter layer",
			arrange: func(t *testing.T, srv *pintest.Server) {
				srv.SetLayers(t, pintest.WeightLayer(srv.SHA256),
					pintest.Layer{MediaType: adapterType, Digest: "sha256:" + otherHash})
			},
			want:  "holds a " + adapterType + " layer",
			state: PinMismatch,
		},
		{
			name: "another model layer in place of the pinned one",
			arrange: func(t *testing.T, srv *pintest.Server) {
				srv.SetLayers(t, pintest.WeightLayer(otherHash))
			},
			want:  "names model layer sha256:" + otherHash + ", not the pinned file",
			state: PinMismatch,
		},
		{
			name: "no model layer",
			arrange: func(t *testing.T, srv *pintest.Server) {
				license := pintest.Layer{MediaType: licenseType, Digest: "sha256:" + otherHash}
				srv.SetLayers(t, license)
			},
			want:  "holds 0 model layers",
			state: PinUnchecked,
		},
		{
			name: "a model layer digest csl cannot read",
			arrange: func(t *testing.T, srv *pintest.Server) {
				srv.SetLayers(t, pintest.WeightLayer(strings.ToUpper(srv.SHA256)))
			},
			want:  "not the pinned file",
			state: PinUnchecked,
		},
		{
			name: "no manifest",
			arrange: func(t *testing.T, srv *pintest.Server) {
				removeFile(t, srv.ManifestPath)
			},
			want:  "csl finds no manifest for " + pintest.Model + " in ",
			state: PinUnchecked,
		},
		{
			name: "a manifest that does not parse",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeFileAt(t, srv.ManifestPath, "{")
			},
			want:  "cannot be parsed",
			state: PinUnchecked,
		},
		{
			name: "a manifest of an unknown type",
			arrange: func(t *testing.T, srv *pintest.Server) {
				doc := pintest.Manifest(pintest.WeightLayer(srv.SHA256))
				doc["mediaType"] = "application/vnd.ollama.manifest.v3+json"
				pintest.WriteJSON(t, srv.ManifestPath, doc)
			},
			want:  "has type application/vnd.ollama.manifest.v3+json, which csl does not know",
			state: PinUnchecked,
		},
		{
			name: "an unknown entry in the models folder",
			arrange: func(t *testing.T, srv *pintest.Server) {
				if err := os.Mkdir(filepath.Join(srv.Models, "manifests-v3"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			want:  "holds manifests-v3, which csl does not know; " + newerOllamaNote,
			state: PinUnchecked,
		},
		{
			name: "a lost+found that is a file",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeFileAt(t, filepath.Join(srv.Models, "lost+found"), "not a folder\n")
			},
			want:  "holds lost+found, which csl does not know; " + newerOllamaNote,
			state: PinUnchecked,
		},
		{
			name: "a lost+found that links to a folder",
			arrange: func(t *testing.T, srv *pintest.Server) {
				err := os.Symlink(t.TempDir(), filepath.Join(srv.Models, "lost+found"))
				if err != nil {
					t.Fatal(err)
				}
			},
			want:  "holds lost+found, which csl does not know; " + newerOllamaNote,
			state: PinUnchecked,
		},
		{
			name: "a stored name in other letter case",
			arrange: func(t *testing.T, srv *pintest.Server) {
				// On a case-insensitive disk this is the same file again.
				upper := filepath.Join(srv.Models, "manifests", "registry.ollama.ai", "library",
					"ACME-EMBED", "0.1B")
				pintest.WriteJSON(t, upper, pintest.Manifest(
					pintest.WeightLayer(srv.SHA256), pintest.WeightLayer(otherHash),
				))
			},
			want:  "holds 2 model layers",
			state: PinMismatch,
		},
		{
			name: "the other spelling of the public host",
			arrange: func(t *testing.T, srv *pintest.Server) {
				pintest.WriteJSON(
					t,
					manifestAt(srv.Models, "manifests", "ollama.com"),
					pintest.Manifest(
						pintest.WeightLayer(srv.SHA256), pintest.WeightLayer(otherHash),
					),
				)
			},
			want:  "holds 2 model layers",
			state: PinMismatch,
		},
		{
			name: "a manifests-v2 entry beside a clean legacy one",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeV2Manifest(t, srv.Models, pintest.Manifest(
					pintest.WeightLayer(srv.SHA256), pintest.WeightLayer(otherHash),
				))
			},
			want:  "holds 2 model layers",
			state: PinMismatch,
		},
		{
			name: "a model file outside a blobs folder",
			arrange: func(t *testing.T, srv *pintest.Server) {
				moved := filepath.Join(srv.Models, "weights", filepath.Base(srv.BlobPath))
				if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(srv.BlobPath, moved); err != nil {
					t.Fatal(err)
				}
				srv.SetModelfile(pintest.Modelfile(moved))
			},
			want:  "is not in a blobs folder; " + newerOllamaNote,
			state: PinUnchecked,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := pintest.New(t)
			tt.arrange(t, srv)
			emb := pinnedEmbedder(t, srv, srv.SHA256)
			assertPinRefused(t, srv, emb, tt.state, tt.want)
		})
	}
}

// TestPinManifestLayouts pins the manifest layouts of Ollama 0.40.19 this
// Mac's models folder shows or the source writes: manifests-v2 names linked
// to manifest blobs, manifest lists whose entries refer to such blobs, and
// a legacy manifest kept as a downgrade anchor beside a v2 one. It also
// pins the entries a models folder may hold beside Ollama's own: dot
// entries, and the lost+found folder of a models folder at the root of its
// own disk.
func TestPinManifestLayouts(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, srv *pintest.Server)
		want    string // "" is a match
		state   string // the state of a refusal
	}{
		{
			name: "manifests-v2 only",
			arrange: func(t *testing.T, srv *pintest.Server) {
				removeFile(t, srv.ManifestPath)
				writeV2Manifest(t, srv.Models, pintest.Manifest(pintest.WeightLayer(srv.SHA256)))
			},
		},
		{
			name: "dot entries such as .DS_Store",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeFileAt(t, filepath.Join(srv.Models, ".DS_Store"), "finder\n")
				writeFileAt(t, filepath.Join(srv.Models, ".cache", "note"), "x\n")
			},
		},
		{
			name: "lost+found at the root of the models disk",
			arrange: func(t *testing.T, srv *pintest.Server) {
				// mkfs makes it for root alone; the folder listing still
				// says it is a folder without csl opening it.
				dir := filepath.Join(srv.Models, "lost+found")
				if err := os.Mkdir(dir, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			},
		},
		{
			name: "a legacy anchor beside manifests-v2",
			arrange: func(t *testing.T, srv *pintest.Server) {
				digest := writeV2Manifest(
					t,
					srv.Models,
					pintest.Manifest(pintest.WeightLayer(srv.SHA256)),
				)
				srv.SetLayers(t, pintest.WeightLayer(srv.SHA256),
					pintest.Layer{MediaType: pintest.ManifestType, Digest: "sha256:" + digest})
			},
		},
		{
			name: "a manifest list of two runners",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeV2Manifest(t, srv.Models, manifestList(t, srv.Models,
					pintest.Manifest(pintest.WeightLayer(srv.SHA256)),
					pintest.Manifest(pintest.WeightLayer(srv.SHA256), pintest.Layer{
						MediaType: licenseType, Digest: "sha256:" + otherHash,
					}),
				))
			},
		},
		{
			name: "a list entry whose blob is not here",
			arrange: func(t *testing.T, srv *pintest.Server) {
				list := manifestList(
					t,
					srv.Models,
					pintest.Manifest(pintest.WeightLayer(srv.SHA256)),
				)
				list["manifests"] = append(list["manifests"].([]map[string]any), map[string]any{
					"mediaType": pintest.ManifestType, "digest": "sha256:" + otherHash, "runner": "mlx",
				})
				writeV2Manifest(t, srv.Models, list)
			},
		},
		{
			name: "a list entry inline",
			arrange: func(t *testing.T, srv *pintest.Server) {
				inline := pintest.Manifest(pintest.WeightLayer(srv.SHA256))
				inline["runner"] = "llamacpp"
				writeV2Manifest(t, srv.Models, map[string]any{
					"schemaVersion": 2,
					"mediaType":     pintest.ManifestListType,
					"manifests":     []map[string]any{inline},
				})
			},
		},
		{
			name: "a list with one entry that loads two files",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeV2Manifest(t, srv.Models, manifestList(
					t,
					srv.Models,
					pintest.Manifest(pintest.WeightLayer(srv.SHA256)),
					pintest.Manifest(
						pintest.WeightLayer(srv.SHA256),
						pintest.WeightLayer(otherHash),
					),
				))
			},
			want:  "holds 2 model layers",
			state: PinMismatch,
		},
		{
			name: "a list with no entry here",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeV2Manifest(t, srv.Models, map[string]any{
					"schemaVersion": 2,
					"mediaType":     pintest.ManifestListType,
					"manifests": []map[string]any{{
						"mediaType": pintest.ManifestType, "digest": "sha256:" + otherHash,
					}},
				})
			},
			want:  "is a list with no entry on this machine",
			state: PinUnchecked,
		},
		{
			name: "a nested list",
			arrange: func(t *testing.T, srv *pintest.Server) {
				writeV2Manifest(t, srv.Models, map[string]any{
					"schemaVersion": 2,
					"mediaType":     pintest.ManifestListType,
					"manifests": []map[string]any{{
						"mediaType": pintest.ManifestListType, "digest": "sha256:" + otherHash,
					}},
				})
			},
			want:  "lists an entry of type " + pintest.ManifestListType,
			state: PinUnchecked,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := pintest.New(t)
			tt.arrange(t, srv)
			emb := pinnedEmbedder(t, srv, srv.SHA256)
			if tt.want != "" {
				assertPinRefused(t, srv, emb, tt.state, tt.want)
				return
			}
			if c := emb.CheckModelFile(context.Background(), true); c.State != PinMatch {
				t.Errorf("check = %+v, want a match", c)
			}
		})
	}
}

// TestPinRefusesCloudModels pins both ways Ollama 0.40.19 marks a model it
// runs on a remote host: a cloud suffix on the name, refused before Ollama
// is asked, and remote_host or remote_model in the /api/show answer.
func TestPinRefusesCloudModels(t *testing.T) {
	for _, name := range []string{"acme-embed:0.1b-cloud", "acme-embed:0.1b:cloud"} {
		t.Run(name, func(t *testing.T) {
			srv := pintest.New(t)
			emb := pinnedEmbedder(t, srv, srv.SHA256)
			emb.Model = name
			assertPinRefused(
				t, srv, emb, PinUnchecked, name+" is an Ollama cloud model, run on a remote host",
			)
			if srv.Shows() != 0 {
				t.Errorf("show requests = %d, want none for a cloud name", srv.Shows())
			}
		})
	}
	t.Run("remote_host in the answer", func(t *testing.T) {
		srv := pintest.New(t)
		srv.SetRemote("https://ollama.com:443", "acme-embed:0.1b")
		emb := pinnedEmbedder(t, srv, srv.SHA256)
		assertPinRefused(
			t,
			srv,
			emb,
			PinUnchecked,
			pintest.Model+" is an Ollama cloud model, run on https://ollama.com:443",
		)
	})
	t.Run("remote_model alone", func(t *testing.T) {
		srv := pintest.New(t)
		srv.SetRemote("", "acme-embed:0.1b")
		emb := pinnedEmbedder(t, srv, srv.SHA256)
		const want = "is an Ollama cloud model, run on a remote host"
		assertPinRefused(t, srv, emb, PinUnchecked, want)
	})
}

// TestPinCacheIsBestEffort pins a hash cache that cannot be written: a file
// that hashes to the pin still matches, one that does not still refuses,
// and nothing is left in the cache folder.
func TestPinCacheIsBestEffort(t *testing.T) {
	srv := pintest.New(t)
	emb := pinnedEmbedder(t, srv, srv.SHA256)
	dir := filepath.Dir(emb.pin.cachePath)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	ctx := context.Background()

	if c := emb.CheckModelFile(ctx, true); c.State != PinMatch {
		t.Errorf("check with a read-only cache = %+v, want a match", c)
	}
	if _, err := emb.Embed(ctx, []string{"a doc"}); err != nil {
		t.Errorf("Embed with a read-only cache = %v, want it sent", err)
	}
	if err := os.WriteFile(srv.BlobPath, []byte("swapped weights\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := emb.CheckModelFile(ctx, false); c.State != PinMismatch {
		t.Errorf("check of swapped bytes with a read-only cache = %+v, want a mismatch", c)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("cache folder holds %d entries, want none", len(entries))
	}
}

// TestPinCacheEntryForAnotherPath pins that a cache entry is trusted only
// for the file it names: an entry claiming the pin for another file of the
// same size and time does not stand in for this file's hash.
func TestPinCacheEntryForAnotherPath(t *testing.T) {
	srv := pintest.New(t)
	named := filepath.Join(filepath.Dir(srv.BlobPath), "sha256-"+otherHash)
	if err := os.WriteFile(named, []byte("not the pinned bytes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.SetModelfile(pintest.Modelfile(named))
	srv.SetLayers(t, pintest.WeightLayer(otherHash))
	emb := pinnedEmbedder(t, srv, otherHash)
	info, err := os.Stat(named)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other.gguf")
	if err := os.WriteFile(other, []byte("not the pinned bytes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = writeModelFileCache(emb.pin.cachePath, modelFileCache{
		Path: other, Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), SHA256: otherHash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c := emb.CheckModelFile(context.Background(), false); c.State != PinMismatch {
		t.Errorf("check = %+v, want the file hashed and a mismatch", c)
	}
}

// hashDeadline is a context whose deadline has passed for the hashing
// alone: Err reports it, while Done is nil, so the /api/show request a
// check sends first still goes out.
type hashDeadline struct{ context.Context }

func (hashDeadline) Err() error { return context.DeadlineExceeded }

// TestPinColdCacheDetail pins the status report of a file the cache does
// not hold yet when hashing outlasts the report's time limit: unchecked,
// with a detail that names the commands that hash it. A fresh check keeps
// the plain error.
func TestPinColdCacheDetail(t *testing.T) {
	srv := pintest.New(t)
	emb := pinnedEmbedder(t, srv, srv.SHA256)
	ctx := hashDeadline{context.Background()}
	c := emb.CheckModelFile(ctx, false)
	if c.State != PinUnchecked || c.Detail != coldCacheDetail {
		t.Errorf("status check = %+v, want unchecked with %q", c, coldCacheDetail)
	}
	if !strings.Contains(coldCacheDetail, "run csl doctor or csl index --docs") {
		t.Errorf("detail %q does not name the commands that hash the file", coldCacheDetail)
	}
	c = emb.CheckModelFile(ctx, true)
	if c.State != PinUnchecked || !strings.Contains(c.Detail, "context deadline exceeded") {
		t.Errorf("fresh check = %+v, want the plain deadline error", c)
	}
}

// assertPinRefused fails unless a fresh check of emb ends in state with
// want in its detail, CheckModel and every embed surface refuse with a
// *PinError carrying it, and srv got no embed request.
func assertPinRefused(
	t *testing.T, srv *pintest.Server, emb *OllamaEmbedder, state, want string,
) {
	t.Helper()
	c := emb.CheckModelFile(context.Background(), true)
	if c.State != state || !strings.Contains(c.Detail, want) {
		t.Errorf("check = %+v, want %s with %q", c, state, want)
	}
	assertPinError(t, "CheckModel", emb.CheckModel(context.Background()), want)
	for name, call := range embedSurfaces {
		assertPinError(t, name, call(context.Background(), emb), want)
	}
	if got := srv.Embeds(); got != 0 {
		t.Errorf("embed requests = %d after a refused check, want 0", got)
	}
}

// manifestAt is the path of the stand-in model's manifest in layout under
// host.
func manifestAt(models, layout, host string) string {
	return filepath.Join(models, layout, host, "library", "acme-embed", "0.1b")
}

// writeV2Manifest stores doc as Ollama 0.40.19 stores a named manifest in
// the manifests-v2 layout: a blob named for its hash, linked from
// ollama.com/library/acme-embed/0.1b. It returns the blob's hash.
func writeV2Manifest(t *testing.T, models string, doc any) string {
	t.Helper()
	sum := writeManifestBlob(t, models, doc)
	link := manifestAt(models, "manifests-v2", "ollama.com")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Dir(link), filepath.Join(models, "blobs", "sha256-"+sum))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, link); err != nil {
		t.Fatal(err)
	}
	return sum
}

// writeManifestBlob writes doc's JSON as a blob named for its hash and
// returns the hash.
func writeManifestBlob(t *testing.T, models string, doc any) string {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	sum := hex.EncodeToString(digest[:])
	writeFileAt(t, filepath.Join(models, "blobs", "sha256-"+sum), string(data))
	return sum
}

// manifestList stores each entry as a manifest blob and returns a manifest
// list that refers to them by digest, one runner each.
func manifestList(t *testing.T, models string, entries ...map[string]any) map[string]any {
	t.Helper()
	runners := []string{"llamacpp", "ggml", "mlx"}
	refs := make([]map[string]any, 0, len(entries))
	for i, e := range entries {
		refs = append(refs, map[string]any{
			"mediaType": pintest.ManifestType,
			"digest":    "sha256:" + writeManifestBlob(t, models, e),
			"runner":    runners[i%len(runners)],
			"format":    "gguf",
		})
	}
	return map[string]any{
		"schemaVersion": 2,
		"mediaType":     pintest.ManifestListType,
		"manifests":     refs,
	}
}

// writeFileAt writes body to path, making its folders.
func writeFileAt(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// removeFile removes path, which must exist.
func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
