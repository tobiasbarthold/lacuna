package corpus

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/feed"
)

// Encoder embeds a document (embed.Model).
type Encoder interface {
	Encode(text string) []float32
}

// UpdateOptions configures Update.
type UpdateOptions struct {
	Harvester *Harvester
	Encoder   Encoder
	Model     string        // vector model name (default embed.DefaultModel)
	Days      int           // v1 days kept and covered: the ranker's 90-day window + rescoring slack (default 100)
	ChunkDays int           // OAI datestamp range per request series (default 7); progress is saved per chunk
	Now       time.Time     // default time.Now
	Budget    time.Duration // stop (resumable) after this long; 0 = no limit
	Logf      func(format string, args ...any)
}

// UpdateStats reports an update.
type UpdateStats struct {
	From, Until string   `json:",omitempty"` // datestamp range harvested
	Pages       int      `json:"pages"`
	Records     int      `json:"records"` // records listed (incl. repeats across sets and old papers)
	Stored      int      `json:"stored"`  // papers written (in scope, v1 in the window)
	Pruned      int64    `json:"pruned"`
	Papers      int64    `json:"papers"`
	Coverage    Coverage `json:"coverage"`
	Complete    bool     `json:"complete"` // false: stopped by Budget, resume with the next update
	Seconds     float64  `json:"seconds"`
}

// Update brings the corpus to the last opt.Days days: the first run (or a longer window)
// harvests the whole window, later runs only the datestamps since the last run (2 days of
// overlap). Papers are kept if their categories map to a Lacuna field with the training
// mapping and they are not biology (pipeline/fetch_arxiv.py); vectors use the training text.
func Update(ctx context.Context, c *DB, opt UpdateOptions) (UpdateStats, error) {
	t0 := time.Now()
	var st UpdateStats
	if opt.Model == "" {
		opt.Model = embed.DefaultModel
	}
	if opt.Days <= 0 {
		opt.Days = 100
	}
	if opt.ChunkDays <= 0 {
		opt.ChunkDays = 7
	}
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	today := opt.Now.UTC().Unix() / day
	start := today - int64(opt.Days)

	if m, err := c.Meta(ctx, MetaModel); err != nil {
		return st, err
	} else if m != opt.Model {
		for _, q := range []string{`DELETE FROM papers`, `DELETE FROM meta`} {
			if _, err := c.DB.ExecContext(ctx, q); err != nil {
				return st, err
			}
		}
		if err := setMeta(ctx, c.DB, MetaModel, opt.Model); err != nil {
			return st, err
		}
	}
	covered, _ := c.Meta(ctx, MetaCoveredFrom)
	until, _ := c.Meta(ctx, MetaHarvestedUntil)
	seedFrom, _ := c.Meta(ctx, "seed_from")
	cov, _ := strconv.ParseInt(covered, 10, 64)
	var from int64
	switch {
	case covered == "" || cov > start: // first run or a longer window: (re)seed [start, today]
		sf, err := strconv.ParseInt(seedFrom, 10, 64)
		if seedFrom == "" || err != nil || sf > start {
			sf = start
			if err := setMeta(ctx, c.DB, "seed_from", fmt.Sprint(sf)); err != nil {
				return st, err
			}
			until = "" // restart the seed
		}
		from = sf
		if u, err := time.Parse("2006-01-02", until); err == nil && u.Unix()/day >= sf {
			from = u.Unix()/day - 2 // resume an interrupted seed
		}
	default:
		u, err := time.Parse("2006-01-02", until)
		if err != nil {
			return st, fmt.Errorf("corpus: bad %s %q", MetaHarvestedUntil, until)
		}
		from = u.Unix()/day - 2
	}
	date := func(d int64) time.Time { return time.Unix(d*day, 0).UTC() }
	st.From, st.Until = date(from).Format("2006-01-02"), date(today).Format("2006-01-02")
	opt.Logf("corpus: harvesting OAI datestamps %s..%s (window from %s)", st.From, st.Until, date(start).Format("2006-01-02"))
	st.Complete = true
	for a := from; a <= today; a += int64(opt.ChunkDays) {
		if opt.Budget > 0 && a > from && time.Since(t0) > opt.Budget {
			st.Complete = false
			opt.Logf("corpus: time budget %v reached at %s; the next update resumes", opt.Budget, date(a).Format("2006-01-02"))
			break
		}
		b := min(a+int64(opt.ChunkDays)-1, today)
		if err := c.harvestChunk(ctx, opt, date(a), date(b), start, &st); err != nil {
			return st, err
		}
		if err := setMeta(ctx, c.DB, MetaHarvestedUntil, date(b).Format("2006-01-02")); err != nil {
			return st, err
		}
	}
	if st.Complete {
		if covered == "" || cov > start {
			sf, _ := strconv.ParseInt(mustMeta(ctx, c, "seed_from"), 10, 64)
			cov = sf
			if _, err := c.DB.ExecContext(ctx, `DELETE FROM meta WHERE key = 'seed_from'`); err != nil {
				return st, err
			}
		}
		cov = max(cov, start)
		if err := setMeta(ctx, c.DB, MetaCoveredFrom, fmt.Sprint(cov)); err != nil {
			return st, err
		}
	}
	res, err := c.DB.ExecContext(ctx, `DELETE FROM papers WHERE day < ?`, start)
	if err != nil {
		return st, err
	}
	st.Pruned, _ = res.RowsAffected()
	if st.Papers, err = c.Count(ctx); err != nil {
		return st, err
	}
	if st.Coverage, err = c.Coverage(ctx); err != nil {
		return st, err
	}
	st.Seconds = time.Since(t0).Seconds()
	return st, nil
}

func mustMeta(ctx context.Context, c *DB, k string) string {
	v, _ := c.Meta(ctx, k)
	return v
}

func (c *DB) harvestChunk(ctx context.Context, opt UpdateOptions, a, b time.Time, start int64, st *UpdateStats) error {
	tx, err := c.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ins, err := tx.PrepareContext(ctx, `INSERT INTO papers(id, day, fields, model, blob) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET day = excluded.day, fields = excluded.fields, model = excluded.model, blob = excluded.blob`)
	if err != nil {
		return err
	}
	defer ins.Close()
	pages, err := opt.Harvester.List(ctx, a, b, func(r Record) error {
		st.Records++
		d := r.V1.Unix() / day
		if d < start {
			return nil // an old paper revised in the window
		}
		fields := feed.ArxivFields(r.Categories)
		if len(fields) == 0 || feed.ArxivIsBio(r.Categories, r.Title) {
			return nil
		}
		fs, _ := json.Marshal(fields)
		blob := embed.EncodeInt8(opt.Encoder.Encode(DocText(r.Title, r.Abstract)))
		if _, err := ins.ExecContext(ctx, "arxiv:"+r.ID, d, string(fs), opt.Model, blob); err != nil {
			return err
		}
		st.Stored++
		return nil
	})
	st.Pages += pages
	if err != nil {
		return err
	}
	return tx.Commit()
}
