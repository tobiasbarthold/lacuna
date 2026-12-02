package contrib

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// Event is the part of a GitHub "issues" webhook payload the bot reads.
type Event struct {
	Action string `json:"action"` // opened | edited | reopened | closed | labeled …
	Issue  Issue  `json:"issue"`
}

// BotResult tells the workflow what to do on GitHub.
type BotResult struct {
	Action       string   `json:"action"` // accepted | rejected | removed | unchanged | ignored
	Kind         Kind     `json:"kind,omitempty"`
	Issue        int      `json:"issue"`
	File         string   `json:"file,omitempty"` // contribution file (relative to the contrib dir's parent)
	Changed      bool     `json:"changed"`        // the file was written or removed
	AddLabels    []string `json:"add_labels"`
	RemoveLabels []string `json:"remove_labels"`
	Comment      string   `json:"comment,omitempty"` // markdown to post ("" = none)
}

// Check processes one issue event against the catalog and the contrib dir: valid
// contributions are written to dir (accepted), invalid or duplicate ones are reported
// (rejected, and an earlier accepted file is withdrawn), issues closed as "not planned"
// are withdrawn (removed). Ordinary issues are ignored.
func Check(ctx context.Context, cat Catalog, ev Event, dir string) (BotResult, error) {
	is := ev.Issue
	res := BotResult{Issue: is.Number, AddLabels: []string{}, RemoveLabels: []string{}}
	c, ok, formErrs := Parse(is)
	if !ok {
		res.Action = "ignored"
		return res, nil
	}
	res.Kind = c.Kind
	res.File = filepath.ToSlash(filepath.Join(filepath.Base(dir), c.Kind.Dir(), fmt.Sprintf("%d.json", c.Issue)))
	switch ev.Action {
	case "opened", "edited", "reopened", "labeled", "unlabeled":
	case "closed":
		if is.StateReason != "not_planned" {
			res.Action = "unchanged"
			return res, nil
		}
		removed, err := Remove(dir, is.Number)
		if err != nil {
			return res, err
		}
		res.Action, res.Changed = "removed", removed
		res.RemoveLabels = []string{LabelAccepted}
		if removed {
			res.Comment = botComment("This contribution was withdrawn (issue closed as not planned); the next daily snapshot drops it.")
		}
		return res, nil
	default:
		res.Action = "ignored"
		return res, nil
	}
	res.AddLabels = []string{LabelContribution, string(c.Kind)}
	reject := func(errs []string, dup string) (BotResult, error) {
		removed, err := Remove(dir, is.Number)
		if err != nil {
			return res, err
		}
		res.Action, res.Changed = "rejected", removed
		res.AddLabels = append(res.AddLabels, LabelNeedsFix)
		res.RemoveLabels = append(res.RemoveLabels, LabelAccepted)
		if dup != "" {
			res.AddLabels = append(res.AddLabels, LabelDuplicate)
		}
		var b strings.Builder
		b.WriteString("Thanks for contributing! This cannot be accepted yet:\n\n")
		for _, e := range errs {
			b.WriteString("- " + e + "\n")
		}
		if dup == "" {
			b.WriteString("\nPlease edit the issue; I check it again on every edit.")
		}
		if removed {
			b.WriteString("\n\nThe previously accepted version is withdrawn until this is fixed.")
		}
		res.Comment = botComment(b.String())
		return res, nil
	}
	if len(formErrs) > 0 {
		return reject(formErrs, "")
	}
	others, err := Load(dir)
	if err != nil {
		return res, err
	}
	errs, dup, err := Validate(ctx, cat, c, others)
	if err != nil {
		return res, err
	}
	if len(errs) > 0 {
		return reject(errs, dup)
	}
	changed, err := c.Save(dir)
	if err != nil {
		return res, err
	}
	res.Changed = changed
	res.AddLabels = append(res.AddLabels, LabelAccepted)
	res.RemoveLabels = append(res.RemoveLabels, LabelNeedsFix, LabelDuplicate)
	if !changed {
		res.Action = "unchanged"
		return res, nil
	}
	res.Action = "accepted"
	res.Comment = botComment(acceptedText(c))
	return res, nil
}

func acceptedText(c Contribution) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Thanks @%s – accepted. ", c.Author)
	switch c.Kind {
	case KindProblem:
		fmt.Fprintf(&b, "**%s** (%s, %s) enters the catalog as `%s` with the next daily snapshot.", c.Problem.Title,
			strings.Join(c.Problem.Fields, ", "), c.Problem.Status, communityID(c.Issue))
	case KindLink:
		fmt.Fprintf(&b, "The paper `%s` will be linked to `%s` (%s) with the next daily snapshot.", c.Link.Paper, c.Link.Problem, c.Link.Relation)
	case KindCorrection:
		fmt.Fprintf(&b, "`%s` of `%s` will be set to %q with the next daily snapshot.", c.Correction.Field, c.Correction.Problem, c.Correction.Value)
	case KindVote:
		fmt.Fprintf(&b, "This issue collects the votes for `%s`.", c.Vote)
	}
	b.WriteString("\n\nEveryone can vote on this with reactions: 👍 ❤️ 🎉 🚀 count as up, 👎 as down (collected daily).")
	if c.Test {
		b.WriteString("\n\n_This is a test issue (label `test`): it is validated and stored but never imported._")
	}
	return b.String()
}

// botComment marks bot comments so they are recognisable.
func botComment(s string) string {
	return "<!-- lacuna-bot -->\n" + s + "\n\n<sub>Lacuna contribution bot · [how contributions work](https://github.com/tobiasbarthold/lacuna/blob/main/docs/snapshot.md#contributions)</sub>"
}
