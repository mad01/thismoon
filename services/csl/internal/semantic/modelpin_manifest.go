package semantic

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The manifest half of the docs model pin. The modelfile Ollama prints names
// the first model layer of a manifest only: Ollama 0.40.19 loads every later
// application/vnd.ollama.image.model layer as a shard of the first
// (Model.ModelShardPaths) and prints nothing for it. So with a pin set, csl
// also reads the manifests Ollama could resolve for the model name, in the
// models folder the FROM path sits in, and refuses unless each lists the
// pinned blob as its one model layer and nothing else that carries weights.
// Whatever csl cannot place in that picture is a refusal, never a pass.

const (
	mediaTypeManifest     = "application/vnd.docker.distribution.manifest.v2+json"
	mediaTypeManifestList = "application/vnd.ollama.manifest.list.v2+json"
	mediaTypeModelLayer   = "application/vnd.ollama.image.model"

	// newerOllamaNote ends a refusal that a store layout csl does not know
	// may cause.
	newerOllamaNote = "the Ollama version may be newer than csl knows"

	ollamaDefaultHost      = "registry.ollama.ai"
	ollamaPublicHost       = "ollama.com"
	ollamaDefaultNamespace = "library"
	ollamaDefaultTag       = "latest"
)

// modelsEntries are the entries Ollama 0.40.19 makes in its models folder.
// Any other one may be a manifest store csl does not read.
var modelsEntries = map[string]bool{
	"blobs":        true,
	"manifests":    true,
	"manifests-v2": true,
	"metadata":     true,
}

// fsckFolder is the folder mkfs makes at the root of an ext2, ext3 or ext4
// file system for fsck to put recovered files in. A models folder at the
// root of its own disk holds it. The file system owns the name, so no
// Ollama keeps a manifest store under it; csl allows it as a folder only,
// the one form mkfs makes.
const fsckFolder = "lost+found"

// extraWeightsError is a manifest csl read whole that lists weights beside
// or instead of the pinned file: a second model layer, another model layer,
// or a projector, adapter, draft or tensor layer. It is a definite finding,
// which the pin check reports as a mismatch; any other manifest refusal is
// a check that could not decide.
type extraWeightsError struct{ detail string }

func (e *extraWeightsError) Error() string { return e.detail }

// inertLayers are the layer types Ollama 0.40.19 never loads as weights:
// text and settings, and the manifest references a legacy manifest carries
// beside a manifests-v2 one so an older Ollama keeps those blobs
// (manifest.WriteLegacyAnchor).
var inertLayers = map[string]bool{
	"application/vnd.ollama.image.template": true,
	"application/vnd.ollama.image.prompt":   true,
	"application/vnd.ollama.image.system":   true,
	"application/vnd.ollama.image.params":   true,
	"application/vnd.ollama.image.license":  true,
	"application/vnd.ollama.image.messages": true,
	mediaTypeManifest:                       true,
	mediaTypeManifestList:                   true,
}

// weightLayers are the other layer types Ollama 0.40.19 loads as weights:
// a projector, an adapter, a draft model and safetensors tensors.
var weightLayers = map[string]bool{
	"application/vnd.ollama.image.projector": true,
	"application/vnd.ollama.image.adapter":   true,
	"application/vnd.ollama.image.draft":     true,
	"application/vnd.ollama.image.tensor":    true,
}

var (
	// ollamaNamePart is a namespace, model or tag Ollama accepts; it never
	// holds a path separator and never starts with a dot.
	ollamaNamePart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	// ollamaHostPart is a host, which may carry a port.
	ollamaHostPart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:-]*$`)
	// ollamaDigestRef is a name Ollama resolves as a blob digest, optionally
	// after a runner, rather than as a model name.
	ollamaDigestRef = regexp.MustCompile(
		`(?i)^(?:(?:mlx|mlxrunner|ggml|llamacpp|llama\.cpp|llama-cpp|llama_cpp):)?` +
			`(?:sha256[:-])?[0-9a-f]{12,64}$`,
	)
)

// ollamaName is a model name split the way Ollama splits it, with its
// defaults applied.
type ollamaName struct {
	host, namespace, model, tag string
}

// isCloudModel reports whether Ollama sends name to its cloud: a ":cloud"
// source suffix, or a tag ending "-cloud".
func isCloudModel(name string) bool {
	_, cloud := splitSourceSuffix(strings.TrimSpace(name))
	return cloud
}

// splitSourceSuffix drops the ":local" or ":cloud" source suffix Ollama
// 0.40.19 reads off a name (modelref.ParseRef), and reports a cloud one. A
// tag ending "-cloud" is a cloud name too; its suffix is kept, since csl
// only refuses such a name.
func splitSourceSuffix(raw string) (base string, cloud bool) {
	i := strings.LastIndex(raw, ":")
	if i < 0 {
		return raw, false
	}
	suffixRaw := strings.TrimSpace(raw[i+1:])
	suffix := strings.ToLower(suffixRaw)
	switch {
	case suffix == "cloud":
		return raw[:i], true
	case suffix == "local":
		return raw[:i], false
	case !strings.Contains(suffixRaw, "/") && strings.HasSuffix(suffix, "-cloud"):
		return raw, true
	}
	return raw, false
}

// parseOllamaName splits name as Ollama 0.40.19 does (model.ParseName after
// the source suffix): the tag after the last ":" past the last "/", then
// model, namespace and host from the right, with the defaults
// registry.ollama.ai, library and latest. A cloud name, a digest reference
// or a name with an invalid part is an error.
func parseOllamaName(name string) (ollamaName, error) {
	base, cloud := splitSourceSuffix(strings.TrimSpace(name))
	if cloud {
		return ollamaName{}, cloudModelError(name, "")
	}
	if ollamaDigestRef.MatchString(base) {
		return ollamaName{}, digestNameError(name)
	}
	n := ollamaName{
		host:      ollamaDefaultHost,
		namespace: ollamaDefaultNamespace,
		tag:       ollamaDefaultTag,
	}
	s := base
	if i := strings.LastIndex(s, ":"); i > strings.LastIndex(s, "/") {
		s, n.tag = s[:i], s[i+1:]
	}
	n.model = s
	if rest, model, ok := cutLast(s, "/"); ok {
		n.model, n.namespace = model, rest
		if host, namespace, ok := cutLast(rest, "/"); ok {
			if _, h, scheme := strings.Cut(host, "://"); scheme {
				host = h
			}
			n.host, n.namespace = host, namespace
		}
	}
	if !ollamaHostPart.MatchString(n.host) || !ollamaNamePart.MatchString(n.namespace) ||
		!ollamaNamePart.MatchString(n.model) || !ollamaNamePart.MatchString(n.tag) {
		return ollamaName{}, fmt.Errorf("%s is not a model name csl can resolve", name)
	}
	if isPublicHost(n.host) && strings.EqualFold(n.namespace, ollamaDefaultNamespace) &&
		strings.EqualFold(n.tag, ollamaDefaultTag) && ollamaDigestRef.MatchString(n.model) {
		return ollamaName{}, digestNameError(name)
	}
	return n, nil
}

// cutLast cuts s around the last sep in it.
func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// isPublicHost reports whether host is one of the two spellings of
// Ollama's own registry, which Ollama treats as one.
func isPublicHost(host string) bool {
	return strings.EqualFold(host, ollamaDefaultHost) || strings.EqualFold(host, ollamaPublicHost)
}

// cloudModelError is the refusal for a model Ollama runs on a remote host;
// host is "" when only the name says so.
func cloudModelError(model, host string) error {
	where := "a remote host"
	if host != "" {
		where = host
	}
	return fmt.Errorf(
		"%s is an Ollama cloud model, run on %s; a pin needs a model loaded from a file on this machine",
		model,
		where,
	)
}

// digestNameError is the refusal for a name Ollama resolves as a blob
// digest instead of a manifest name.
func digestNameError(model string) error {
	return fmt.Errorf(
		"%s names a blob by digest; a pin needs a model name whose manifest csl can read", model,
	)
}

// checkManifests refuses unless every manifest Ollama could read for name,
// in the models folder that holds weightPath, lists the blob want as its
// one model layer and nothing else that carries weights.
func checkManifests(weightPath, name, want string) error {
	models, err := modelsDir(weightPath)
	if err != nil {
		return err
	}
	n, err := parseOllamaName(name)
	if err != nil {
		return err
	}
	if err := checkModelsLayout(models); err != nil {
		return err
	}
	paths, err := manifestPaths(models, n)
	if err != nil {
		return fmt.Errorf("look up the manifest for %s: %w", name, err)
	}
	if len(paths) == 0 {
		return fmt.Errorf("csl finds no manifest for %s in %s; %s", name, models, newerOllamaNote)
	}
	for _, path := range paths {
		if err := checkManifestFile(models, path, want); err != nil {
			return fmt.Errorf("the manifest for %s at %s %w", name, path, err)
		}
	}
	return nil
}

// modelsDir returns the Ollama models folder the blob at weightPath sits in:
// Ollama names every blob <models>/blobs/sha256-<hex>, so the folder is the
// one the server uses, whatever HOME or OLLAMA_MODELS csl runs with.
func modelsDir(weightPath string) (string, error) {
	blobs := filepath.Dir(weightPath)
	if filepath.Base(blobs) != "blobs" {
		return "", fmt.Errorf(
			"the model file %s is not in a blobs folder; %s", weightPath, newerOllamaNote,
		)
	}
	return filepath.Dir(blobs), nil
}

// checkModelsLayout refuses a models folder holding an entry Ollama 0.40.19
// does not make: a newer Ollama may keep manifests there that csl does not
// read. Dot files and a lost+found folder are left alone. The entry type
// comes from the folder listing, so a lost+found only root may open passes,
// and a lost+found that is a file or a link refuses.
func checkModelsLayout(models string) error {
	entries, err := os.ReadDir(models)
	if err != nil {
		return fmt.Errorf("read the Ollama models folder: %w", err)
	}
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), "."), modelsEntries[e.Name()]:
			continue
		case e.Name() == fsckFolder && e.IsDir():
			continue
		}
		return fmt.Errorf(
			"the Ollama models folder %s holds %s, which csl does not know; %s",
			models, e.Name(), newerOllamaNote,
		)
	}
	return nil
}

// manifestPaths returns every manifest file in models that Ollama could
// read for n: the manifests-v2 layout and the older manifests one, under
// both spellings of a public host, and every stored name that differs from
// n only in letter case, since Ollama matches names that way.
func manifestPaths(models string, n ollamaName) ([]string, error) {
	hosts := []string{n.host}
	if isPublicHost(n.host) {
		hosts = []string{ollamaDefaultHost, ollamaPublicHost}
	}
	var paths []string
	for _, layout := range []string{"manifests-v2", "manifests"} {
		for _, host := range hosts {
			if layout == "manifests-v2" {
				host = strings.ReplaceAll(host, ":", "%3A")
			}
			found, err := foldPaths(
				filepath.Join(models, layout),
				host,
				n.namespace,
				n.model,
				n.tag,
			)
			if err != nil {
				return nil, err
			}
			paths = append(paths, found...)
		}
	}
	return paths, nil
}

// foldPaths returns the paths below dir whose names match parts, one level
// each, with no regard to letter case. A level that does not exist matches
// nothing.
func foldPaths(dir string, parts ...string) ([]string, error) {
	if len(parts) == 0 {
		return []string{dir}, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), parts[0]) {
			continue
		}
		found, err := foldPaths(filepath.Join(dir, e.Name()), parts[1:]...)
		if err != nil {
			return nil, err
		}
		paths = append(paths, found...)
	}
	return paths, nil
}

// ollamaManifest is the part of an Ollama manifest, or manifest list, the
// check reads.
type ollamaManifest struct {
	MediaType string           `json:"mediaType"`
	Config    manifestLayer    `json:"config"`
	Layers    []manifestLayer  `json:"layers"`
	Manifests []ollamaManifest `json:"manifests"`
	// Digest names the manifest blob a list entry refers to.
	Digest string `json:"digest"`
}

// manifestLayer is one layer of a manifest.
type manifestLayer struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
}

// isReference reports whether m is a list entry that only names the
// manifest blob holding its layers.
func (m ollamaManifest) isReference() bool {
	return m.Digest != "" && m.Config.Digest == "" && len(m.Layers) == 0
}

// checkManifestFile refuses the manifest at path unless what Ollama loads
// from it is the blob want alone. Each entry of a manifest list is checked,
// since Ollama picks one by runner; an entry whose manifest blob is not on
// disk is one Ollama cannot pick, and at least one must be.
func checkManifestFile(models, path, want string) error {
	m, err := readManifest(path)
	if err != nil {
		return err
	}
	switch m.MediaType {
	case "", mediaTypeManifest:
		return checkWeightLayers(m.Layers, want)
	case mediaTypeManifestList:
		return checkManifestList(models, m.Manifests, want)
	default:
		return fmt.Errorf("has type %s, which csl does not know; %s", m.MediaType, newerOllamaNote)
	}
}

// checkManifestList checks every entry of a manifest list Ollama could
// pick.
func checkManifestList(models string, entries []ollamaManifest, want string) error {
	checked := 0
	for _, e := range entries {
		if e.MediaType != "" && e.MediaType != mediaTypeManifest {
			return fmt.Errorf(
				"lists an entry of type %s, which csl does not know; %s",
				e.MediaType,
				newerOllamaNote,
			)
		}
		if e.isReference() {
			m := blobName.FindStringSubmatch(e.Digest)
			if m == nil {
				return fmt.Errorf("lists an entry with digest %q, which csl cannot read", e.Digest)
			}
			resolved, err := readManifest(filepath.Join(models, "blobs", "sha256-"+m[1]))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if resolved.MediaType != "" && resolved.MediaType != mediaTypeManifest {
				return fmt.Errorf("lists an entry of type %s, which csl does not read; %s",
					resolved.MediaType, newerOllamaNote)
			}
			e = resolved
		}
		if err := checkWeightLayers(e.Layers, want); err != nil {
			return err
		}
		checked++
	}
	if checked == 0 {
		return errors.New("is a list with no entry on this machine")
	}
	return nil
}

// readManifest reads and decodes the manifest at path. A missing file keeps
// fs.ErrNotExist in its chain.
func readManifest(path string) (ollamaManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ollamaManifest{}, fmt.Errorf("cannot be read: %w", err)
	}
	var m ollamaManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return ollamaManifest{}, fmt.Errorf("cannot be parsed (%w); %s", err, newerOllamaNote)
	}
	return m, nil
}

// checkWeightLayers refuses layers unless they hold one model layer, the
// blob want, and otherwise only inert ones. Ollama loads every model layer
// after the first as a shard of it, and a projector, adapter, draft or
// tensor layer as weights of its own; a layer type csl does not know may be
// weights too. Known weights other than want are an *extraWeightsError; no
// model layer, an unreadable digest or an unknown type is a plain error.
func checkWeightLayers(layers []manifestLayer, want string) error {
	var models []string
	for _, l := range layers {
		switch {
		case l.MediaType == mediaTypeModelLayer:
			models = append(models, l.Digest)
		case inertLayers[l.MediaType]:
		case weightLayers[l.MediaType]:
			return &extraWeightsError{fmt.Sprintf(
				"holds a %s layer, which Ollama loads beside the pinned file", l.MediaType,
			)}
		default:
			return fmt.Errorf(
				"holds a layer of type %s, which csl does not know; %s",
				l.MediaType,
				newerOllamaNote,
			)
		}
	}
	if len(models) != 1 {
		detail := fmt.Sprintf(
			"holds %d model layers; a pin covers a model of exactly one", len(models),
		)
		if len(models) == 0 {
			return errors.New(detail)
		}
		return &extraWeightsError{detail}
	}
	m := blobName.FindStringSubmatch(models[0])
	if m != nil && m[1] == want {
		return nil
	}
	detail := fmt.Sprintf("names model layer %s, not the pinned file", models[0])
	if m == nil {
		// A digest csl cannot read may still be the pinned file to Ollama.
		return errors.New(detail)
	}
	return &extraWeightsError{detail}
}
