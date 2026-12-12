package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/mad01/thismoon/kit/evalbatch"
	"github.com/mad01/thismoon/tools/humanizer/internal/judge"
)

// batchDef is the batch's fingerprint, which kit/evalbatch saves as the
// run directory's batch.json with the first start time added: what the
// jobs in its state were sent, so a resume that would send them something
// else is refused (checkResume). A case's label, bucket and split are not
// in it: a row is built from them when it is collected, so a label edit
// needs no new call and does not block a resume.
type batchDef struct {
	Prompt  string            `json:"prompt"` // a hash of judge.SystemPrompt
	Backend string            `json:"backend"`
	Reps    int               `json:"reps"`
	Cases   map[string]string `json:"cases"` // case id to a hash of its text as sent
	Arms    map[string]string `json:"arms"`  // arm id to its model, temperature and effort
}

// def returns the definition of the batch, built from its jobs.
func (b *batch) def() batchDef {
	d := batchDef{
		Prompt: shortHash(judge.SystemPrompt), Backend: b.backend,
		Cases: map[string]string{}, Arms: map[string]string{},
	}
	for _, j := range b.jobs {
		d.Reps = max(d.Reps, j.rep+1) // reps count from 0
		d.Cases[j.c.ID] = shortHash(j.c.Text)
		d.Arms[j.arm.ID] = armSettings(j.arm)
	}
	return d
}

// armSettings is what an arm puts on the wire besides the passage.
func armSettings(a Arm) string {
	return fmt.Sprintf("%s (temperature %s, effort %s)", a.Model, tempCell(a), orDash(a.Effort))
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// resumable names each way the batch now, def, cannot resume the batch
// saved, the run directory's batch.json.
func resumable(saved json.RawMessage, def batchDef) ([]string, error) {
	var was batchDef
	if err := json.Unmarshal(saved, &was); err != nil {
		return nil, err
	}
	return checkResume(was, def), nil
}

// checkResume names each way the batch now cannot resume the batch saved.
// A resume may add cases, arms and reps. It may not drop any, since a
// dropped job's run would be left with no job to run, and every job both
// batches hold must be sent what it was sent: the same prompt, backend,
// case text and arm settings.
func checkResume(saved, now batchDef) []string {
	var diffs []string
	if now.Prompt != saved.Prompt {
		diffs = append(
			diffs,
			fmt.Sprintf("the judge prompt is %s, was %s", now.Prompt, saved.Prompt),
		)
	}
	if now.Backend != saved.Backend {
		diffs = append(diffs, fmt.Sprintf("the backend is %s, was %s", now.Backend, saved.Backend))
	}
	if now.Reps < saved.Reps {
		diffs = append(diffs, fmt.Sprintf("-reps is %d, was %d", now.Reps, saved.Reps))
	}
	diffs = append(diffs, evalbatch.ChangedIDs("case", saved.Cases, now.Cases, textChange)...)
	diffs = append(diffs, evalbatch.ChangedIDs("arm", saved.Arms, now.Arms, armChange)...)
	return diffs
}

func textChange(saved, now string) string {
	if now == saved {
		return ""
	}
	return "its text changed"
}

func armChange(saved, now string) string {
	if now == saved {
		return ""
	}
	return fmt.Sprintf("it is %s, was %s", now, saved)
}
