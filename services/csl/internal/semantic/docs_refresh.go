package semantic

import (
	"context"

	"github.com/mad01/thismoon/services/csl/internal/repo/config"
)

// DocsRefreshMaxFiles is the most changed files a docs search embeds before
// it answers, and DocsRefreshMaxBytes the most bytes they may hold together.
// With the default model on a warm local Ollama, embedding runs at about
// 16 KB a second: a median note (about 6 KB, 8 sections) takes about 0.4 s,
// a large one (about 17 KB) about 0.9 s and a 47 KB one about 3 s. So five
// median notes add about 2 s, and the size bound keeps any search's wait
// near 3 s at most. More than either, such as after a pull, or one file
// over the size bound, waits for the next build. Dropping a gone file needs
// no model and counts against neither.
const (
	DocsRefreshMaxFiles = 5
	DocsRefreshMaxBytes = 48 << 10
)

// DocsRefresh lets a docs search bring the stores it reads up to date with
// their checkouts first, by the rule a build uses: the same file listing
// and content hashes, the same embedding, the same pin check. It works per
// store, only on files the search's path filter covers, and only on stores
// built with the configured model, width, pin and chunker; a store missing
// or built another way waits for a build, as before. It embeds with no lock
// held, and takes the writers' lock only to merge what it embedded into
// the store file and save it.
type DocsRefresh struct {
	// Prepare runs before the first file is embedded, as a build's does: the
	// backend check, or under a pin a fresh hash of the model file. It runs
	// with no lock held. A refresh that only drops files does not run it.
	// Nil skips it.
	Prepare func(context.Context) error
	// Lock takes the lock every index writer holds, without waiting, and
	// returns its release. An error means another writer holds it: the
	// search then answers from what it embedded without saving it. Nil takes
	// no lock beyond this process's own.
	Lock func() (unlock func(), err error)
}

// docsRefreshGate lets one search in this process refresh at a time. A
// second search waits for the first, then plans again from the store file
// and finds the files already embedded, so the two never embed the same
// file twice. Searches in two processes can, which costs model time only:
// the merge keeps the store correct.
var docsRefreshGate = make(chan struct{}, 1)

// run brings the stores in opened up to date for the files under scope, and
// returns how many changed files the store files still lack after it. It
// never fails the search: whatever stops it from embedding leaves those
// files out of the store file and counts them, and gone files are still
// dropped.
func (r *DocsRefresh) run(ctx context.Context, q DocsQuery, scope string, opened []openedStore) int {
	left := make([]int, len(opened))
	pass := refreshPass{r: r, q: q, scope: scope, files: DocsRefreshMaxFiles, bytes: DocsRefreshMaxBytes}
	var stale []int
	worth := false
	for i, o := range opened {
		plan, held, ok := searchPlan(o.store, o.src, scope)
		if !ok {
			continue
		}
		left[i] = plan.size() + held
		if plan.size() > 0 {
			stale = append(stale, i)
			worth = worth || len(plan.remove) > 0 || pass.fits(plan.embed)
		}
	}
	if worth {
		select {
		case docsRefreshGate <- struct{}{}:
			for _, i := range stale {
				left[i] = pass.refresh(ctx, &opened[i])
			}
			<-docsRefreshGate
		case <-ctx.Done():
		}
	}
	total := 0
	for _, n := range left {
		total += n
	}
	return total
}

// searchPlan is what a search changes in store: the plan against the
// checkout the store was built from (planBuilt), kept to scope, without the
// files whose current content the model already refused; held counts
// those. ok is false when the store cannot be planned.
func searchPlan(store *Store, src config.DocsSource, scope string) (plan docsPlan, held int, ok bool) {
	plan, ok = planBuilt(store, src)
	if !ok {
		return docsPlan{}, 0, false
	}
	plan, held = plan.within(scope).skipRefused()
	return plan, held, true
}

// lock takes the writers' lock without waiting.
func (r *DocsRefresh) lock() (unlock func(), err error) {
	if r.Lock == nil {
		return func() {}, nil
	}
	return r.Lock()
}

// refreshPass is one search's refresh: how many files, and how many bytes
// of them, it may still embed, and whether the backend is ready.
type refreshPass struct {
	r            *DocsRefresh
	q            DocsQuery
	scope        string
	files, bytes int
	// prepared is set once Prepare ran, failed once it or an embed failed.
	prepared, failed bool
}

// fits reports whether the pass may still embed changes: no more files and
// no more bytes than it has left.
func (p *refreshPass) fits(changes []docsChange) bool {
	size := 0
	for _, c := range changes {
		size += len(c.content)
	}
	return len(changes) <= p.files && size <= p.bytes
}

// refresh brings o's store up to date for the files under the pass's
// scope. It plans again from the store file, which another search in this
// process may have saved meanwhile, embeds with no lock held, then merges
// under the writers' lock. When it cannot embed the changed files it still
// drops the gone ones, which needs no model. It returns how many changed
// files the store file still lacks.
func (p *refreshPass) refresh(ctx context.Context, o *openedStore) int {
	if !p.current(o) {
		// Another writer removed the store or replaced it with one built
		// another way: search the one loaded, and count what the search
		// knew of.
		plan, held, _ := searchPlan(o.store, o.src, p.scope)
		return plan.size() + held
	}
	plan, held, ok := searchPlan(o.store, o.src, p.scope)
	if !ok || plan.size() == 0 {
		return held
	}
	embedded, ok := p.embed(ctx, o.store.RepoName(), plan.embed)
	if !ok {
		held += len(plan.embed)
		plan.embed = nil
		if plan.size() == 0 {
			return held
		}
	}
	return held + p.merge(o, plan, embedded)
}

// current points o at the store file as it is now, reading it again only
// when a save replaced it since o was read, and reports whether that store
// is one the search reads: built with its model, width and pin. A save the
// check misses costs model time only, since merge reads the file again.
func (p *refreshPass) current(o *openedStore) bool {
	if sameStoreFile(o.info, o.path) {
		return true
	}
	store, info, err := loadStoreFile(o.path)
	if err != nil || !store.builtWith(p.q.Model, p.q.Embedder.Dim(), p.q.ModelSHA256) {
		return false
	}
	o.store, o.info = store, info
	return true
}

// ready runs Prepare before the pass's first embed and reports whether the
// backend may embed n files. A plan that only drops files needs no backend.
func (p *refreshPass) ready(ctx context.Context, n int) bool {
	if n == 0 {
		return true
	}
	if !p.prepared {
		p.prepared = true
		if p.r.Prepare != nil && p.r.Prepare(ctx) != nil {
			p.failed = true
		}
	}
	return !p.failed
}

// embed embeds each of changes apart from any store, with no lock held, and
// reports whether it did. It embeds nothing when changes do not fit what
// the pass has left or the backend is not ready; any error but a refusal
// ends it and the pass's embedding.
func (p *refreshPass) embed(ctx context.Context, repoName string, changes []docsChange) ([]docsEmbedding, bool) {
	if !p.fits(changes) || !p.ready(ctx, len(changes)) {
		return nil, false
	}
	out := make([]docsEmbedding, 0, len(changes))
	for _, c := range changes {
		e, err := embedDocsFile(ctx, p.q.Embedder, repoName, c)
		if err != nil {
			p.failed = true
			return nil, false
		}
		out = append(out, e)
		p.files--
		p.bytes -= len(c.content)
	}
	return out, true
}

// merge takes the writers' lock, reads o's store file again, writes what
// the pass embedded and dropped into it and saves it, and returns how many
// of the plan's files the file still lacks. A file whose entry another
// writer changed since the plan is left as that writer saved it; the next
// search or build picks it up. With the lock held elsewhere, the file
// replaced by a store built another way or the save failing, the answer
// still gets the merge, in memory, and the plan's files count as lacking.
func (p *refreshPass) merge(o *openedStore, plan docsPlan, embedded []docsEmbedding) int {
	unlock, err := p.r.lock()
	if err != nil {
		mergeDocs(o.store, plan, embedded)
		return plan.size()
	}
	defer unlock()
	// Read the file every time, not only when its identity, size or
	// modification time changed: with inodes reused and mtimes in whole
	// seconds that check can miss a save, and saving over it would lose it.
	store, _, err := loadStoreFile(o.path)
	if err != nil || !store.builtWith(p.q.Model, p.q.Embedder.Dim(), p.q.ModelSHA256) ||
		store.RepoPath() != o.store.RepoPath() {
		mergeDocs(o.store, plan, embedded)
		return plan.size()
	}
	merged, left := mergeDocs(store, plan, embedded)
	o.store = store
	if merged > 0 && store.Save(o.path) != nil {
		return plan.size()
	}
	return left
}

// mergeDocs writes embedded and plan's removals into store, each only where
// store's entry for the file is still the one the plan was made from. It
// returns how many files it changed, and how many of the plan's files store
// still lacks: the refused ones and those it left out, but for a file
// another writer already stored with the content this search embedded.
func mergeDocs(store *Store, plan docsPlan, embedded []docsEmbedding) (merged, left int) {
	now := store.Files()
	for _, e := range embedded {
		switch {
		case plan.unchanged(now, e.rel):
			e.put(store)
			merged++
			if e.refusal != "" {
				left++
			}
		case e.refusal != "" || now[e.rel] != e.hash:
			left++
		}
	}
	for _, rel := range plan.remove {
		if !plan.unchanged(now, rel) {
			left++
			continue
		}
		store.DeleteFile(rel)
		merged++
	}
	return merged, left
}
