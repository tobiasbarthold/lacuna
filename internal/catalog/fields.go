package catalog

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// AMS MSC2020 top-level classes that are physics (70 mechanics of particles … 86 geophysics)
// and biology (92, out of scope). Every other class is mathematics (68 = computer science
// counts as mathematics; AI is assigned by keywords).
var (
	amsPhysics = map[int]bool{70: true, 74: true, 76: true, 78: true, 80: true, 81: true, 82: true, 83: true, 85: true, 86: true}
	amsBiology = map[int]bool{92: true}
)

// reAI matches text that makes a problem an AI problem (in addition to its other fields).
var reAI = regexp.MustCompile(`(?i)\b(machine learning|neural networks?|deep learning|reinforcement learning|` +
	`large language models?|artificial intelligence|statistical learning|learning theory|PAC[- ]learn\w*|` +
	`learnability|transformers? (?:model|architecture|network)s?|gradient descent|generative models?)\b`)

// rePhysics matches lefttosolve fields / tags that are physics.
var rePhysics = regexp.MustCompile(`(?i)physics|quantum|relativity|cosmolog|astrophys|particle|thermodynamic|statistical mechanics|fluid`)

// reBiology matches field names / section titles that are biology (excluded).
var reBiology = regexp.MustCompile(`(?i)\b(biology|biophysics|biological|bioinformatics|genetics|ecology|neuroscience)\b`)

// fieldsFromAMS maps AMS classes to fields. bioOnly is true when every class is biology.
func fieldsFromAMS(codes []int) (fs []model.Field, bioOnly bool) {
	bio := 0
	for _, c := range codes {
		switch {
		case amsBiology[c]:
			bio++
		case amsPhysics[c]:
			fs = append(fs, model.FieldPhysics)
		default:
			fs = append(fs, model.FieldMath)
		}
	}
	return model.NormalizeFields(fs), bio > 0 && bio == len(codes)
}

// withAI adds the AI field when any text matches the AI keywords.
func withAI(fs []model.Field, texts ...string) []model.Field {
	for _, t := range texts {
		if t != "" && reAI.MatchString(t) {
			return model.NormalizeFields(append(fs, model.FieldAI))
		}
	}
	return model.NormalizeFields(fs)
}

// isBiology reports whether a field/section/category name is biology.
func isBiology(name string) bool { return reBiology.MatchString(name) }

var reMoney = regexp.MustCompile(`([$£€])\s*([0-9][0-9,.]*)\s*(k|K|thousand|million|M)?`)

// approximate exchange rates for ranking only (prize sizes span orders of magnitude).
var toUSD = map[string]float64{"$": 1, "£": 1.25, "€": 1.08}

// parsePrize normalizes a prize string ("$5000", "$1,000", "no", "") and returns the
// text to store and the approximate amount in USD (0 if none or unknown).
func parsePrize(s string) (string, float64) {
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "", "no", "none", "null", "n/a", "-":
		return "", 0
	}
	m := reMoney.FindStringSubmatch(s)
	if m == nil {
		return s, 0
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(m[2], ",", ""), 64)
	if err != nil {
		return s, 0
	}
	switch m[3] {
	case "k", "K", "thousand":
		v *= 1e3
	case "million", "M":
		v *= 1e6
	}
	return s, v * toUSD[m[1]]
}
