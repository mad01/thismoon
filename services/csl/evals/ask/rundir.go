package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mad01/thismoon/kit/evalbatch"
)

// batchDef is the batch's fingerprint, which kit/evalbatch saves as the
// run directory's batch.json with the first start time added: what the
// jobs in its state were sent, so a resume that would send them something
// else is refused (resumable). Grading is not in it: a row is graded when
// it is collected, with the case as it is now, so a pattern edit needs no
// new call and does not block a resume.
type batchDef struct {
	Prompt   string                 `json:"prompt"` // promptHash
	Via      string                 `json:"via"`
	Reps     int                    `json:"reps"`
	Messages map[string]caseMessage `json:"messages"` // by case id
	Arms     map[string]string      `json:"arms"`     // arm id to its model and effort
	// Legacy is the case hashes of a batch.json from before Messages, each
	// over a case's message and grading fields together (upgradeLegacy).
	Legacy map[string]string `json:"cases,omitempty"`
}

// caseMessage fingerprints the message a case's jobs send: a hash of the
// whole, and of the parts that say what changed when the whole differs.
type caseMessage struct {
	Hash     string       `json:"hash"`
	Question string       `json:"question"` // a hash of the question
	Files    []corpusHash `json:"files"`    // the corpus in rank order
}

// corpusHash is one corpus file and a hash of its text.
type corpusHash struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

// def returns the definition of the batch, built from its jobs.
func (b *batch) def() batchDef {
	d := batchDef{
		Prompt: promptHash(), Via: b.via,
		Messages: map[string]caseMessage{}, Arms: map[string]string{},
	}
	for _, j := range b.jobs {
		d.Reps = max(d.Reps, j.rep)
		if _, ok := d.Messages[j.c.ID]; !ok {
			d.Messages[j.c.ID] = messageOf(j.c, j.corpus)
		}
		d.Arms[j.arm.ID] = fmt.Sprintf(
			"%s at %s effort",
			j.arm.Model,
			cmp.Or(j.arm.Effort, "default"),
		)
	}
	return d
}

// messageOf fingerprints the message c's jobs send over corpus.
func messageOf(c Case, corpus Corpus) caseMessage {
	m := caseMessage{
		Hash:     shortHash(buildMessage(corpus, c.Question)),
		Question: shortHash(c.Question),
	}
	for _, f := range corpus.Files {
		m.Files = append(
			m.Files,
			corpusHash{Path: f.Path, Hash: shortHash(strings.Join(f.lines, "\n"))},
		)
	}
	return m
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// resumable names each way the batch now, def, cannot resume the batch
// saved, the run directory's batch.json, read as a batchDef from before
// message fingerprints too (upgradeLegacy).
func (b *batch) resumable(saved json.RawMessage, def batchDef) ([]string, error) {
	var was batchDef
	if err := json.Unmarshal(saved, &was); err != nil {
		return nil, err
	}
	diffs := upgradeLegacy(&was, def, b.jobs)
	return append(diffs, checkResume(was, def)...), nil
}

// checkResume names each way the batch now cannot resume the batch saved.
// A resume may add cases, arms and reps. It may not drop any, since a
// dropped job's run would be left with no job to run, and every job both
// batches hold must be sent what it was sent: the same prompt, backend,
// case message and arm.
func checkResume(saved, now batchDef) []string {
	var diffs []string
	if now.Prompt != saved.Prompt {
		diffs = append(
			diffs,
			fmt.Sprintf("the worker prompt is %s, was %s", now.Prompt, saved.Prompt),
		)
	}
	if now.Via != saved.Via {
		diffs = append(diffs, fmt.Sprintf("the backend is %s, was %s", now.Via, saved.Via))
	}
	if now.Reps < saved.Reps {
		diffs = append(diffs, fmt.Sprintf("-reps is %d, was %d", now.Reps, saved.Reps))
	}
	diffs = append(
		diffs,
		evalbatch.ChangedIDs("case", saved.Messages, now.Messages, messageChange)...)
	diffs = append(diffs, evalbatch.ChangedIDs("arm", saved.Arms, now.Arms, armChange)...)
	return diffs
}

func armChange(saved, now string) string {
	if now == saved {
		return ""
	}
	return fmt.Sprintf("it is %s, was %s", now, saved)
}

// messageChange says how the message a case sends now differs from the
// one its jobs were sent, or "" when it does not. With the same question
// and the same file texts in the same order, ask.Message itself changed.
func messageChange(saved, now caseMessage) string {
	if now.Hash == saved.Hash {
		return ""
	}
	if now.Question != saved.Question {
		return "its question changed"
	}
	was, is := hashedPaths(saved.Files), hashedPaths(now.Files)
	if !slices.Equal(was, is) {
		return "its search returned other files: " + pathChange(was, is)
	}
	var changed []string
	for i, f := range now.Files {
		if f.Hash != saved.Files[i].Hash {
			changed = append(changed, f.Path)
		}
	}
	if len(changed) > 0 {
		return "its corpus file changed: " + strings.Join(changed, ", ")
	}
	return "its message is built another way"
}

func hashedPaths(files []corpusHash) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

// pathChange names the paths is gained and lost against was, or says the
// same paths came back in another order.
func pathChange(was, is []string) string {
	var parts []string
	if gained := without(is, was); len(gained) > 0 {
		parts = append(parts, "gained "+strings.Join(gained, ", "))
	}
	if lost := without(was, is); len(lost) > 0 {
		parts = append(parts, "lost "+strings.Join(lost, ", "))
	}
	if len(parts) == 0 {
		return "the same files in another order"
	}
	return strings.Join(parts, " and ")
}

// without returns the items of xs that ys does not hold.
func without(xs, ys []string) []string {
	var out []string
	for _, x := range xs {
		if !slices.Contains(ys, x) {
			out = append(out, x)
		}
	}
	return out
}

// upgradeLegacy fills saved.Messages from a batch.json written before it
// had them, whose Legacy hashes each cover a case's message and grading
// fields together. A case whose hash still matches now was sent the same
// message; one whose hash differs is returned as a change, since the old
// hash cannot say whether its message or only its grading changed.
func upgradeLegacy(saved *batchDef, now batchDef, jobs []job) []string {
	if saved.Messages != nil || saved.Legacy == nil {
		return nil
	}
	legacy := map[string]string{}
	for _, j := range jobs {
		legacy[j.c.ID] = legacyCaseHash(j.c, j.corpus)
	}
	saved.Messages = map[string]caseMessage{}
	var diffs []string
	for _, id := range slices.Sorted(maps.Keys(saved.Legacy)) {
		hash, ok := legacy[id]
		switch {
		case !ok:
			saved.Messages[id] = caseMessage{} // checkResume reports it as not selected
		case hash == saved.Legacy[id]:
			saved.Messages[id] = now.Messages[id]
		default:
			diffs = append(diffs, fmt.Sprintf("case %s: its message or its grading changed "+
				"(this batch.json is from before message fingerprints and cannot say which)", id))
		}
	}
	return diffs
}

// legacyCaseHash is a case's hash in a batch.json from before message
// fingerprints: one hash over the message, the split and the grading
// fields.
func legacyCaseHash(c Case, corpus Corpus) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q %q %d", buildMessage(corpus, c.Question),
		c.Split, c.Expected, c.Forbidden, c.MaxAnswerChars)
	return hex.EncodeToString(h.Sum(nil)[:8])
}
