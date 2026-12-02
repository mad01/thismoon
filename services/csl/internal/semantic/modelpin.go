package semantic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The docs model pin. When semantic.docs.model_sha256 is set, csl asks
// Ollama which file the docs model name loads (POST /api/show), hashes that
// file itself, and refuses to embed unless the hash is the pin and the
// model's manifests name that file as the only weights (modelpin_manifest.go).
// Ollama never re-checks a model file already on disk, so the name it
// reports is only a claim; the hash proves the bytes.

const (
	// DefaultDocsModelSHA256 is the SHA-256 of the GGUF file csl publishes for
	// DefaultDocsModel (Qwen3-Embedding-0.6B-Q8_0.gguf, a release of this
	// repo). It never pins on its own: a pin is a literal in config. Status
	// and doctor use it to say that a pin, or a file seen, is that file.
	DefaultDocsModelSHA256 = "06507c7b42688469c4e7298b0a1e16deff06caf291cf0a5b278c308249c3e439"

	// PinStatusTimeout bounds a whole pin check made for a status report,
	// so a slow Ollama or disk never stalls csl_index_info.
	PinStatusTimeout = 2 * time.Second

	// pinShowTimeout bounds the /api/show call of every pin check.
	pinShowTimeout = 5 * time.Second
	// modelFileCacheName is the hash cache in the docs index directory.
	modelFileCacheName = "model-file.json"
	// pinDoctorHint ends every pin error outside csl doctor.
	pinDoctorHint = "csl doctor runs the check (docs-model-pin)"
	// hashBufSize is the read size while hashing the model file; the context
	// is checked between reads.
	hashBufSize = 1 << 20
)

// The states a pin check ends in.
const (
	// PinOff means no pin is set: the check only reads the name Ollama
	// reports, and embedding goes ahead as without a pin.
	PinOff = "off"
	// PinMatch means the file Ollama loads hashes to the pin.
	PinMatch = "match"
	// PinMismatch means Ollama names another file, the file's bytes hash to
	// something else, or a manifest of the model lists weights beside or
	// instead of the pinned file.
	PinMismatch = "mismatch"
	// PinUnchecked means the check could not decide; embedding is refused.
	PinUnchecked = "unchecked"
)

// How a check came by the hash in ModelCheck.Seen.
const (
	// SeenByHash is a hash csl computed from the file's bytes.
	SeenByHash = "hashed"
	// SeenByName is the digest in the file name Ollama reports, not hashed.
	SeenByName = "name"
)

// ModelCheck is the outcome of one pin check, as status, csl_index_info and
// doctor report it.
type ModelCheck struct {
	// Pinned is semantic.docs.model_sha256, empty when no pin is set.
	Pinned string `json:"pinned,omitempty"`
	// Seen is the hash of the model file: computed (SeenByHash) or read
	// from the file name Ollama reports (SeenByName). Empty when unknown.
	Seen   string `json:"seen,omitempty"`
	SeenBy string `json:"seen_by,omitempty"`
	// State is PinOff, PinMatch, PinMismatch or PinUnchecked.
	State string `json:"state"`
	// Detail says why a check did not match, or why a name is unknown.
	Detail string `json:"detail,omitempty"`
}

// Err returns nil when the check lets embedding go ahead (a match, or no
// pin) and a *PinError carrying Detail otherwise.
func (c ModelCheck) Err() error {
	if c.State == PinMatch || c.State == PinOff {
		return nil
	}
	return &PinError{Detail: c.Detail}
}

// PinError is a pin check that refuses embedding.
type PinError struct {
	// Detail is the cause, without the "docs model pin" prefix.
	Detail string
}

func (e *PinError) Error() string {
	return "docs model pin: " + e.Detail + "; " + pinDoctorHint
}

// modelPin is what a docs embedder needs to check its pin.
type modelPin struct {
	// sha256 is the pinned hash, lowercase hex; empty means no pin.
	sha256 string
	// cachePath is the hash cache file; empty when the docs index directory
	// does not resolve, and then every check hashes the file.
	cachePath string
}

// newModelPin returns the pin for sha256, with its cache in the docs index
// directory.
func newModelPin(sha256 string) modelPin {
	if sha256 == "" {
		return modelPin{}
	}
	dir, err := DefaultDocsIndexDir()
	if err != nil {
		return modelPin{sha256: sha256}
	}
	return modelPin{sha256: sha256, cachePath: filepath.Join(dir, modelFileCacheName)}
}

// ModelPin returns the pinned SHA-256 of the model file, or "" when the
// embedder has no pin.
func (o *OllamaEmbedder) ModelPin() string { return o.pin.sha256 }

// checkPin is the gate every embed request passes first: with a pin set it
// runs a check that may use the hash cache, and returns its refusal.
func (o *OllamaEmbedder) checkPin(ctx context.Context) error {
	if o.pin.sha256 == "" {
		return nil
	}
	return o.CheckModelFile(ctx, false).Err()
}

// CheckModelFile checks the file Ollama loads for o.Model against the pin.
// With no pin it reports the digest in the file name Ollama gives and the
// state PinOff. With fresh the file is hashed whatever the cache holds;
// without it a cache entry for the same path, size and modification time
// stands in for the hash. A file that hashes to the pin passes only when
// the manifests Ollama could read for the name list it as the one weight
// file (checkManifests): a manifest that lists other weights is a mismatch,
// one csl cannot read or place is unchecked.
func (o *OllamaEmbedder) CheckModelFile(ctx context.Context, fresh bool) ModelCheck {
	check := ModelCheck{Pinned: o.pin.sha256}
	file, err := o.showModelFile(ctx)
	if o.pin.sha256 == "" {
		check.State = PinOff
		if err != nil {
			check.Detail = err.Error()
			return check
		}
		check.Seen, check.SeenBy = file.digest, SeenByName
		return check
	}
	if err != nil {
		return check.refuse(PinUnchecked, err.Error())
	}
	check.Seen, check.SeenBy = file.digest, SeenByName
	if file.digest != o.pin.sha256 {
		// The name alone already differs, so no file is read.
		return check.refuse(PinMismatch, fmt.Sprintf(
			"Ollama serves %s from file sha256 %s, the pin is %s",
			o.Model,
			file.digest,
			o.pin.sha256,
		))
	}
	if !isLoopbackURL(o.Endpoint) {
		return check.refuse(PinUnchecked, notLocalDetail(o.Endpoint))
	}
	sum, err := o.pin.fileHash(ctx, file.path, fresh)
	var unreadable *unreadableFileError
	switch {
	case errors.As(err, &unreadable):
		return check.refuse(PinUnchecked, notLocalDetail(o.Endpoint)+": "+unreadable.Error())
	case !fresh && errors.Is(err, context.DeadlineExceeded):
		return check.refuse(PinUnchecked, coldCacheDetail)
	case err != nil:
		return check.refuse(PinUnchecked, err.Error())
	}
	check.Seen, check.SeenBy = sum, SeenByHash
	if sum != o.pin.sha256 {
		return check.refuse(PinMismatch, fmt.Sprintf(
			"file %s hashes to %s, the pin is %s", file.path, sum, o.pin.sha256,
		))
	}
	if err := checkManifests(file.path, o.Model, o.pin.sha256); err != nil {
		return check.refuse(manifestState(err), err.Error())
	}
	check.State = PinMatch
	return check
}

// manifestState is the state a manifest refusal ends in: a mismatch when a
// manifest lists weights beside or instead of the pinned file, unchecked
// when csl could not read or place what it found.
func manifestState(err error) string {
	var extra *extraWeightsError
	if errors.As(err, &extra) {
		return PinMismatch
	}
	return PinUnchecked
}

// coldCacheDetail is the refusal of a check that is not fresh and ran out
// of time hashing a file the cache does not hold, as a status report does.
const coldCacheDetail = "the model file is not hashed yet, and hashing it takes longer " +
	"than this report waits; run csl doctor or csl index --docs to hash it"

// refuse returns c ended in state with detail.
func (c ModelCheck) refuse(state, detail string) ModelCheck {
	c.State, c.Detail = state, detail
	return c
}

// notLocalDetail is the refusal for a model file csl cannot read.
func notLocalDetail(endpoint string) string {
	return fmt.Sprintf(
		"cannot read the model file here; a pin needs Ollama on this machine (%s)", endpoint,
	)
}

// isLoopbackURL reports whether endpoint names this machine: the host
// localhost or a loopback IP address.
func isLoopbackURL(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// modelFile is the weight file Ollama names for a model.
type modelFile struct {
	path   string
	digest string // the hex digest in the file name
}

// ollamaShowResponse is the part of POST /api/show a pin check reads.
type ollamaShowResponse struct {
	Modelfile string `json:"modelfile"`
	// RemoteHost and RemoteModel are set for a model Ollama runs elsewhere.
	RemoteHost  string `json:"remote_host"`
	RemoteModel string `json:"remote_model"`
}

// showModelFile asks Ollama which file o.Model loads. A cloud model is
// refused before Ollama is asked: Ollama 0.40.19 proxies both /api/show and
// /api/embed for one to its cloud, whose answer may name a path that also
// exists here.
func (o *OllamaEmbedder) showModelFile(ctx context.Context) (modelFile, error) {
	if isCloudModel(o.Model) {
		return modelFile{}, cloudModelError(o.Model, "")
	}
	show, err := o.showModel(ctx)
	if err != nil {
		return modelFile{}, err
	}
	if show.RemoteHost != "" || show.RemoteModel != "" {
		return modelFile{}, cloudModelError(o.Model, show.RemoteHost)
	}
	noSingleFile := checkFailure("Ollama names no single GGUF file for " + o.Model)
	path, err := modelfileWeightPath(show.Modelfile)
	switch {
	case errors.Is(err, errManyWeights):
		return modelFile{}, fmt.Errorf("%s loads more than one weight file", o.Model)
	case err != nil:
		return modelFile{}, noSingleFile
	}
	digest, ok := blobDigest(path)
	if !ok {
		return modelFile{}, noSingleFile
	}
	return modelFile{path: path, digest: digest}, nil
}

// checkFailure is a reason a pin check fails, worded as the detail the
// check reports; it names Ollama first, so it is not built by fmt.Errorf.
type checkFailure string

func (f checkFailure) Error() string { return string(f) }

// showModel returns what Ollama answers /api/show with for o.Model.
func (o *OllamaEmbedder) showModel(ctx context.Context) (ollamaShowResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, pinShowTimeout)
	defer cancel()
	var show ollamaShowResponse
	body, err := json.Marshal(map[string]string{"model": o.Model})
	if err != nil {
		return show, fmt.Errorf("marshal ollama show request: %w", err)
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, o.Endpoint+"/api/show", bytes.NewReader(body),
	)
	if err != nil {
		return show, fmt.Errorf("cannot ask Ollama at %s: %w", o.Endpoint, err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := o.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return show, fmt.Errorf("cannot ask Ollama at %s: %w", o.Endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return show, fmt.Errorf("model %s is not in Ollama; load the pinned file", o.Model)
	case resp.StatusCode != http.StatusOK:
		return show, fmt.Errorf("cannot ask Ollama at %s: /api/show returned status %d",
			o.Endpoint, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&show); err != nil {
		return show, fmt.Errorf("cannot ask Ollama at %s: decode /api/show: %w", o.Endpoint, err)
	}
	return show, nil
}

var (
	// errNoWeightFile is a modelfile whose first command is not one FROM
	// naming a file.
	errNoWeightFile = errors.New("semantic: modelfile names no weight file")
	// errManyWeights is a modelfile that names a second weight file.
	errManyWeights = errors.New("semantic: modelfile names more than one weight file")
)

// weightCommands are the modelfile commands that name a weight file Ollama
// loads.
var weightCommands = []string{"FROM", "ADAPTER", "DRAFT"}

// modelfileWeightPath returns the path in the FROM line of a modelfile
// Ollama printed, and refuses a modelfile that names a second weight file.
//
// Ollama writes the FROM of the model's own file as the first command, after
// its "#" header, and every other value (template, system prompt, license,
// messages) after it, with the newlines inside a value left raw. So the
// first command line is the only one Ollama wrote for the weights: it must
// be FROM, or nothing is trusted. Every later line is read raw, quoting
// ignored, and any one that starts with a weight command refuses the whole
// modelfile. A value cannot hide a line from that scan, since no quote is
// honoured, and cannot forge the first command, since it comes after it.
// A real second FROM (a projector), ADAPTER or DRAFT is refused the same
// way, since csl would hash only one of the files Ollama loads.
func modelfileWeightPath(modelfile string) (string, error) {
	path, found := "", false
	for raw := range strings.SplitSeq(modelfile, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		word, arg := splitCommand(line)
		if !found {
			if word != "FROM" || arg == "" {
				return "", errNoWeightFile
			}
			path, found = arg, true
			continue
		}
		for _, w := range weightCommands {
			if word == w {
				return "", errManyWeights
			}
		}
	}
	if !found {
		return "", errNoWeightFile
	}
	return path, nil
}

// splitCommand splits a modelfile line into its first word and the rest,
// trimmed.
func splitCommand(line string) (word, arg string) {
	i := strings.IndexAny(line, " \t")
	if i < 0 {
		return line, ""
	}
	return line[:i], strings.TrimSpace(line[i+1:])
}

// blobName is the base name of an Ollama blob file: the digest algorithm,
// a dash (a colon in older stores) and the hex digest.
var blobName = regexp.MustCompile(`^sha256[-:]([0-9a-f]{64})$`)

// blobDigest returns the hex digest in the name of path, an absolute path
// to an Ollama blob, or false when path is no such path.
func blobDigest(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	m := blobName.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// modelFileCache is the one entry the hash cache holds: the hash of the
// file at Path while it had Size and its modification time was MtimeNS.
type modelFileCache struct {
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	MtimeNS  int64     `json:"mtime_ns"`
	SHA256   string    `json:"sha256"`
	HashedAt time.Time `json:"hashed_at"`
}

// fileHash returns the SHA-256 of the file at path. A symlink is resolved
// first, and the file it reaches must be a regular file; the cache is keyed
// by that resolved path, so a link moved to another file never reuses the
// old file's hash. Without fresh, a cache entry for the same path, size and
// modification time is used instead of reading the file. The cache is
// best-effort: one that cannot be written only means the next check hashes
// the file again, and the hash returned is always the one just computed.
func (p modelPin) fileHash(ctx context.Context, path string, fresh bool) (string, error) {
	real, info, err := regularFile(path)
	if err != nil {
		return "", err
	}
	if !fresh && p.cachePath != "" {
		if c, ok := readModelFileCache(p.cachePath); ok && c.Path == real &&
			c.Size == info.Size() && c.MtimeNS == info.ModTime().UnixNano() {
			return c.SHA256, nil
		}
	}
	sum, err := hashModelFile(ctx, real, info)
	if err != nil {
		return "", err
	}
	if p.cachePath != "" {
		_ = writeModelFileCache(p.cachePath, modelFileCache{
			Path:     real,
			Size:     info.Size(),
			MtimeNS:  info.ModTime().UnixNano(),
			SHA256:   sum,
			HashedAt: time.Now().UTC(),
		})
	}
	return sum, nil
}

// unreadableFileError is a model file csl cannot read where it runs.
type unreadableFileError struct {
	err error
}

func (e *unreadableFileError) Error() string { return e.err.Error() }

func (e *unreadableFileError) Unwrap() error { return e.err }

// regularFile resolves every symlink in path and returns the real path and
// its info. A path that does not resolve, or reaches anything but a regular
// file, is an *unreadableFileError.
func regularFile(path string) (string, os.FileInfo, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, &unreadableFileError{err}
	}
	info, err := os.Lstat(real)
	if err != nil {
		return "", nil, &unreadableFileError{err}
	}
	if !info.Mode().IsRegular() {
		return "", nil, &unreadableFileError{fmt.Errorf("%s is not a regular file", real)}
	}
	return real, info, nil
}

// hashModelFile streams the SHA-256 of the regular file at real, which had
// info when it was resolved. The file is refused when what was opened is
// not that file, or when it changed while it was read.
func hashModelFile(ctx context.Context, real string, info os.FileInfo) (string, error) {
	f, err := os.Open(real)
	if err != nil {
		return "", &unreadableFileError{err}
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", real, err)
	}
	if !os.SameFile(info, opened) || !sameShape(info, opened) {
		return "", fmt.Errorf("file %s changed while csl hashed it", real)
	}
	h := sha256.New()
	buf := make([]byte, hashBufSize)
	for {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("hash %s: %w", real, err)
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("hash %s: %w", real, err)
		}
	}
	after, err := os.Lstat(real)
	if err != nil || !os.SameFile(info, after) || !sameShape(info, after) {
		return "", fmt.Errorf("file %s changed while csl hashed it", real)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sameShape reports whether a and b have the same size and modification
// time.
func sameShape(a, b os.FileInfo) bool {
	return a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// readModelFileCache returns the cache entry at path, or false when there is
// none that reads.
func readModelFileCache(path string) (modelFileCache, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return modelFileCache{}, false
	}
	var c modelFileCache
	if err := json.Unmarshal(data, &c); err != nil || c.SHA256 == "" {
		return modelFileCache{}, false
	}
	return c, true
}

// writeModelFileCache writes entry to path atomically, readable by the
// owner only.
func writeModelFileCache(path string, entry modelFileCache) error {
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the model file hash cache: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, modelFileCacheName+".tmp.*")
	if err != nil {
		return fmt.Errorf("write the model file hash cache in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, path, err)
	}
	return nil
}

// PublishedNote returns a note for status and doctor when hash is the file
// csl publishes for DefaultDocsModel, or "" otherwise.
func PublishedNote(hash string) string {
	if hash != DefaultDocsModelSHA256 {
		return ""
	}
	return "the file csl publishes for " + DefaultDocsModel
}
