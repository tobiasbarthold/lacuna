package feed

import (
	"context"
	"math"
	"sort"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Backend lets the Merger see items stored by earlier crawls.
type Backend interface {
	ResolveKey(ctx context.Context, key string) (id string, ok bool, err error)
	LoadItem(ctx context.Context, id string) (model.Item, bool, error)
}

// TitleRef is an id/title pair used to seed title-similarity matching.
type TitleRef struct{ ID, Title string }

// MergeStats counts what the Merger did.
type MergeStats struct {
	Incoming    int // items passed to Add
	Merged      int // items folded into an already known item (same batch or stored)
	CrossSource int // merges where the two records came from different sources
	ByKey       int // merges found via id / alias / canonical URL
	ByTitle     int // merges found via title similarity
}

// Rename records that a stored item must be re-keyed to a stronger id.
type Rename struct{ From, To string }

// Merger merges items across sources: by arXiv id and other canonical ids,
// by canonical URL (url:<sha1> aliases) and by title similarity.
type Merger struct {
	be       Backend
	items    map[string]*model.Item
	order    []string
	keys     map[string]string
	loaded   map[string]bool // canonical ids that already exist in the store (before renames)
	renames  []Rename
	observed map[string]map[string]float64
	titles   *titleIndex
	Stats    MergeStats
}

// NewMerger creates a Merger. be may be nil (pure in-memory merging);
// recent seeds title matching with stored items.
func NewMerger(be Backend, recent []TitleRef) *Merger {
	m := &Merger{be: be, items: map[string]*model.Item{}, keys: map[string]string{}, loaded: map[string]bool{},
		observed: map[string]map[string]float64{}, titles: newTitleIndex()}
	for _, r := range recent {
		m.titles.add(r.ID, r.Title)
	}
	return m
}

// itemKeys returns all keys an incoming item is known under.
func itemKeys(it *model.Item) []string {
	keys := []string{it.ID}
	keys = append(keys, it.Aliases...)
	if it.URL != "" {
		if k := KeyForURL(it.URL); k != it.ID {
			keys = append(keys, k)
		}
	}
	return uniq(keys)
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// resolve maps a key to a canonical id known in the batch or the store.
func (m *Merger) resolve(ctx context.Context, key string) (string, error) {
	if id, ok := m.keys[key]; ok {
		return id, nil
	}
	if m.be == nil {
		return "", nil
	}
	id, ok, err := m.be.ResolveKey(ctx, key)
	if err != nil || !ok {
		return "", err
	}
	if err := m.ensureLoaded(ctx, id); err != nil {
		return "", err
	}
	if cur, ok := m.keys[id]; ok {
		id = cur
	}
	if _, ok := m.items[id]; !ok {
		return "", nil // dangling alias in the store
	}
	return id, nil
}

// ensureLoaded pulls a stored item into the batch.
func (m *Merger) ensureLoaded(ctx context.Context, id string) error {
	if _, ok := m.keys[id]; ok {
		return nil
	}
	if m.be == nil {
		return nil
	}
	it, ok, err := m.be.LoadItem(ctx, id)
	if err != nil || !ok {
		return err
	}
	m.loaded[id] = true
	m.put(&it)
	for _, k := range itemKeys(&it) {
		m.keys[k] = it.ID
	}
	return nil
}

func (m *Merger) put(it *model.Item) {
	if _, ok := m.items[it.ID]; !ok {
		m.order = append(m.order, it.ID)
	}
	m.items[it.ID] = it
	m.titles.add(it.ID, it.Title)
}

func strongConflict(a, b string) bool {
	return a != b && model.IsStrongID(a) && model.IsStrongID(b)
}

func sameSourceOnly(a, b *model.Item) bool {
	as := map[string]bool{}
	for _, s := range a.Sources {
		as[s.Source] = true
	}
	for _, s := range b.Sources {
		if !as[s.Source] {
			return false
		}
	}
	return true
}

// Add merges one incoming item into the batch.
func (m *Merger) Add(ctx context.Context, in model.Item) error {
	m.Stats.Incoming++
	in.Fields = model.NormalizeFields(in.Fields)
	keys := itemKeys(&in)
	in.Aliases = keys[1:]
	var targets []string
	for _, k := range keys {
		id, err := m.resolve(ctx, k)
		if err != nil {
			return err
		}
		if id != "" && !contains(targets, id) {
			targets = append(targets, id)
		}
	}
	// Never fold two different strong ids (e.g. two arXiv papers) together.
	sort.SliceStable(targets, func(i, j int) bool { return model.IDPriority(targets[i]) > model.IDPriority(targets[j]) })
	var keep []string
	for _, t := range targets {
		ok := !strongConflict(t, in.ID)
		for _, k := range keep {
			if strongConflict(t, k) {
				ok = false
			}
		}
		if ok {
			keep = append(keep, t)
		}
	}
	byTitle := false
	if len(keep) == 0 {
		if id := m.titles.best(in.Title, in.ID); id != "" {
			if err := m.ensureLoaded(ctx, id); err != nil {
				return err
			}
			if cur, ok := m.keys[id]; ok {
				id = cur
			}
			if _, ok := m.items[id]; ok && !strongConflict(id, in.ID) {
				keep = []string{id}
				byTitle = true
			}
		}
	}
	observed := in.Signals
	if len(keep) == 0 {
		it := in
		m.put(&it)
		for _, k := range keys {
			m.keys[k] = it.ID
		}
		m.addObserved(it.ID, observed)
		return nil
	}
	// Merge everything into the target with the strongest id.
	final := keep[0]
	if model.IDPriority(in.ID) > model.IDPriority(final) {
		final = in.ID
	}
	base := m.items[keep[0]]
	m.Stats.Merged++
	if byTitle {
		m.Stats.ByTitle++
	} else {
		m.Stats.ByKey++
	}
	if !sameSourceOnly(&in, base) {
		m.Stats.CrossSource++
	}
	for _, t := range keep[1:] {
		other := m.items[t]
		base.Merge(*other)
		m.drop(t, base.ID)
	}
	base.Merge(in)
	if final != base.ID {
		m.rekey(base, final)
	}
	for _, k := range keys {
		m.keys[k] = base.ID
	}
	for _, a := range base.Aliases {
		m.keys[a] = base.ID
	}
	m.titles.add(base.ID, base.Title)
	m.addObserved(base.ID, observed)
	return nil
}

// drop removes merged-away item t from the batch (recording a rename if stored).
func (m *Merger) drop(t, into string) {
	if m.loaded[t] {
		m.renames = append(m.renames, Rename{From: t, To: into})
	}
	m.moveObserved(t, into)
	delete(m.items, t)
	m.titles.remove(t)
	for k, v := range m.keys {
		if v == t {
			m.keys[k] = into
		}
	}
}

// rekey changes base's id to final.
func (m *Merger) rekey(base *model.Item, final string) {
	old := base.ID
	if m.loaded[old] {
		m.renames = append(m.renames, Rename{From: old, To: final})
	}
	base.Aliases = uniq(append(base.Aliases, old))
	base.ID = final
	base.Aliases = removeStr(base.Aliases, final)
	delete(m.items, old)
	m.items[final] = base
	for i, id := range m.order {
		if id == old {
			m.order[i] = final
		}
	}
	m.moveObserved(old, final)
	m.titles.remove(old)
	for k, v := range m.keys {
		if v == old {
			m.keys[k] = final
		}
	}
	m.keys[old] = final
}

func (m *Merger) addObserved(id string, sig map[string]float64) {
	if len(sig) == 0 {
		return
	}
	if m.observed[id] == nil {
		m.observed[id] = map[string]float64{}
	}
	for k, v := range sig {
		m.observed[id][k] = v
	}
}

func (m *Merger) moveObserved(from, to string) {
	if from == to {
		return
	}
	m.addObserved(to, m.observed[from])
	delete(m.observed, from)
}

// Items returns the merged items in insertion order.
func (m *Merger) Items() []model.Item {
	var out []model.Item
	seen := map[string]bool{}
	for _, id := range m.order {
		it, ok := m.items[id]
		if !ok || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		out = append(out, *it)
	}
	return out
}

// Observed returns the signal values observed in this batch for item id.
func (m *Merger) Observed(id string) map[string]float64 { return m.observed[id] }

// Renames returns stored items that must be re-keyed, in order.
func (m *Merger) Renames() []Rename { return m.renames }

// IsStored reports whether the item (by its current id) was loaded from the store.
func (m *Merger) IsStored(it model.Item) bool {
	if m.loaded[it.ID] {
		return true
	}
	for _, r := range m.renames {
		if r.To == it.ID {
			return true
		}
	}
	return false
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func removeStr(xs []string, s string) []string {
	var out []string
	for _, x := range xs {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

// ---- title index ----

type titleEntry struct {
	id       string
	norm     string
	shingles map[string]struct{}
}

type titleIndex struct {
	entries  map[string]*titleEntry
	postings map[string]map[string]struct{} // word -> ids
}

func newTitleIndex() *titleIndex {
	return &titleIndex{entries: map[string]*titleEntry{}, postings: map[string]map[string]struct{}{}}
}

var stopwords = map[string]bool{"a": true, "an": true, "the": true, "of": true, "for": true, "and": true, "in": true,
	"on": true, "to": true, "with": true, "via": true, "is": true, "are": true, "from": true, "by": true, "at": true,
	"as": true, "we": true, "how": true, "what": true, "why": true, "your": true, "our": true, "its": true, "it": true}

func (ti *titleIndex) add(id, title string) {
	n := NormalizeTitle(title)
	if len([]rune(n)) < MinTitleLen {
		ti.remove(id)
		return
	}
	if e, ok := ti.entries[id]; ok && e.norm == n {
		return
	}
	ti.remove(id)
	ti.entries[id] = &titleEntry{id: id, norm: n}
	for _, w := range words(n) {
		if stopwords[w] {
			continue
		}
		p := ti.postings[w]
		if p == nil {
			p = map[string]struct{}{}
			ti.postings[w] = p
		}
		p[id] = struct{}{}
	}
}

func (ti *titleIndex) remove(id string) {
	e, ok := ti.entries[id]
	if !ok {
		return
	}
	for _, w := range words(e.norm) {
		if p := ti.postings[w]; p != nil {
			delete(p, id)
		}
	}
	delete(ti.entries, id)
}

// best returns the id of the most similar indexed title (>= TitleSimThreshold),
// skipping candidates whose strong id conflicts with selfID.
func (ti *titleIndex) best(title, selfID string) string {
	n := NormalizeTitle(title)
	if len([]rune(n)) < MinTitleLen {
		return ""
	}
	var qw []string
	for _, w := range uniq(words(n)) {
		if !stopwords[w] {
			qw = append(qw, w)
		}
	}
	if len(qw) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, w := range qw {
		p := ti.postings[w]
		if len(p) > 5000 { // too common to discriminate
			continue
		}
		for id := range p {
			counts[id]++
		}
	}
	need := int(math.Ceil(float64(len(qw)) * 0.5))
	qs := TitleShingles(n)
	bestID, bestSim := "", 0.0
	for id, c := range counts {
		if c < need || id == selfID || strongConflict(id, selfID) {
			continue
		}
		e := ti.entries[id]
		if e.shingles == nil {
			e.shingles = TitleShingles(e.norm)
		}
		if s := Jaccard(qs, e.shingles); s >= TitleSimThreshold && (s > bestSim || (s == bestSim && id < bestID)) {
			bestID, bestSim = id, s
		}
	}
	return bestID
}
