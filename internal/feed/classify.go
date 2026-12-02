package feed

import (
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Keyword lists for field classification of free text (HN, GitHub, labs, Quanta).
// Single words match whole tokens; entries with a space match as phrases;
// entries ending in '*' match token prefixes.
var fieldKeywords = map[model.Field][]string{
	model.FieldAI: {
		"ai", "agi", "llm", "llms", "gpt", "chatgpt", "genai", "rlhf", "lora", "qlora", "rag", "nlp", "mcp",
		"machine learning", "deep learning", "neural net*", "neural network*", "language model*",
		"transformer*", "diffusion model*", "reinforcement learning", "artificial intelligence",
		"computer vision", "multimodal", "embedding*", "fine-tun*", "finetun*", "pytorch", "tensorflow", "jax",
		"openai", "anthropic", "deepmind", "hugging face", "huggingface", "mistral", "llama*", "claude",
		"gemini", "qwen*", "deepseek*", "gemma", "inference", "vllm", "llama.cpp", "ollama", "gguf",
		"agentic", "ai agent*", "coding agent*", "chatbot*", "tokenizer*", "attention mechanism", "mixture of experts",
		"moe", "text-to-image", "text-to-speech", "speech recognition", "stable diffusion", "robot*", "robotics",
		"interpretability", "pretrain*", "pre-train*", "distillation",
		"quantization", "cuda", "tpu", "tpus", "neurips", "icml", "iclr", "cvpr", "emnlp", "vlm", "vlms",
		"sora", "midjourney", "copilot", "perceptron", "backpropagation", "gradient descent", "large language",
		"open weight*", "foundation model*", "ai model*", "frontier model*", "reasoning model*", "world model*",
	},
	model.FieldMath: {
		"math", "maths", "mathematics", "mathematical", "mathematician*", "theorem*", "conjecture*", "lemma*",
		"proofs", "formal proof*", "mathematical proof*", "lean4", "lean 4", "mathlib", "coq", "rocq", "isabelle", "agda", "number theory", "prime number*", "primes",
		"topology", "topological", "algebra*", "algebraic", "geometry", "geometric", "combinatori*", "riemann",
		"erdos", "erdős", "calculus", "polynomial*", "graph theory", "probability theory", "category theory",
		"homotopy", "manifold*", "fibonacci", "fermat", "hilbert", "euler", "gauss*", "galois",
		"arithmetic", "set theory", "knot theory", "aperiodic", "sphere packing", "langlands", "olympiad",
		"formalization", "formalized", "millennium prize", "fields medal", "abel prize",
		"group theory", "differential equation*", "pde", "pdes", "matrix multiplication", "symmetry",
	},
	model.FieldPhysics: {
		"physics", "physicist*", "quantum", "particle*", "cosmology", "cosmological", "black hole*",
		"gravitational", "gravity", "relativity", "string theory", "dark matter", "dark energy", "neutrino*",
		"higgs", "cern", "lhc", "fusion", "plasma", "superconduct*", "condensed matter", "astrophysic*",
		"telescope", "jwst", "galaxy", "galaxies", "qubit*", "spacetime", "thermodynamic*", "photon*",
		"fermion*", "boson*", "entanglement", "hadron*", "collider", "quark*", "gluon*", "electrons",
		"supernova*", "big bang", "cosmic inflation", "wormhole*", "magnetism", "magnetic field*", "laser*",
		"semiconductor physics", "tokamak", "stellarator", "muon*", "antimatter", "nuclear physics", "quantum optics",
		"superfluid*", "topological insulator*", "graphene", "metamaterial*", "exoplanet*", "astronomy",
		"astronomer*", "pulsar*", "quasar*", "ligo", "gravitational wave*", "standard model", "symmetry breaking",
	},
}

// bioKeywords mark biology/medicine content, which is out of scope.
var bioKeywords = []string{
	"biology", "biological", "bioinformatic*", "biomedical", "biomedicine", "medical", "medicine", "clinical",
	"clinic*", "patient*", "disease*", "cancer*", "tumor*", "tumour*", "protein*", "genom*", "gene", "genes",
	"genetic*", "dna", "rna", "mrna", "chromatin", "cell biology", "single-cell", "enzyme*", "antibod*", "virus*",
	"viral", "pathology", "radiology", "drug discovery", "drug*", "healthcare", "health", "neuron*",
	"neuroscience", "brain", "molecular biology", "microbio*", "bacteri*", "vaccine*", "epidemi*", "ecology",
	"evolutionary biology", "species", "organism*", "biotech*", "pharma*", "ehr", "mri", "ct scan*", "x-ray*",
	"surgical", "surgery", "diagnos*", "alzheimer*", "covid*", "sars-cov-2", "immun*", "transcriptom*",
	"proteom*", "omics", "crispr", "biomarker*", "histopatholog*", "dermatolog*", "cardio*", "oncolog*",
}

// matcher tests normalized text against keyword patterns.
type matcher struct {
	words    map[string]bool
	prefixes []string
	phrases  []string
}

func newMatcher(kws []string) *matcher {
	m := &matcher{words: map[string]bool{}}
	for _, k := range kws {
		star := strings.HasSuffix(k, "*")
		n := NormalizeTitle(strings.TrimSuffix(k, "*"))
		switch {
		case strings.Contains(n, " "):
			if star {
				m.phrases = append(m.phrases, " "+n)
			} else {
				m.phrases = append(m.phrases, " "+n+" ")
			}
		case star:
			m.prefixes = append(m.prefixes, n)
		default:
			m.words[n] = true
		}
	}
	return m
}

// count returns the number of keyword hits in already-normalized text.
func (m *matcher) count(norm string) int {
	n := 0
	padded := " " + norm + " "
	for _, p := range m.phrases {
		if strings.Contains(padded, p) {
			n++
		}
	}
	for _, w := range words(norm) {
		if m.words[w] {
			n++
			continue
		}
		for _, p := range m.prefixes {
			if strings.HasPrefix(w, p) {
				n++
				break
			}
		}
	}
	return n
}

var (
	fieldMatchers = func() map[model.Field]*matcher {
		out := map[model.Field]*matcher{}
		for f, kws := range fieldKeywords {
			out[f] = newMatcher(kws)
		}
		return out
	}()
	bioMatcher = newMatcher(bioKeywords)
)

// Classify returns the fields the text is about (keyword hits >= minHits per field).
func Classify(text string, minHits int) []model.Field {
	norm := NormalizeTitle(text)
	var out []model.Field
	for _, f := range model.AllFields {
		if fieldMatchers[f].count(norm) >= minHits {
			out = append(out, f)
		}
	}
	return out
}

// IsBio reports whether text is about biology/medicine (out of scope).
func IsBio(text string) bool {
	return bioMatcher.count(NormalizeTitle(text)) > 0
}
