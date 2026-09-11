package match

import (
	"colending/internal/ruleset"
)

// TrainingExample is one labelled feature vector: 1.0 for a pair that is a
// genuine cross-source relationship (same business event, different
// sources), 0.0 for a pair that is not.
type TrainingExample struct {
	Features map[string]float64
	Label    float64
}

// TrainLogisticRegression fits a logistic-regression model by batch gradient
// descent — plain, dependency-free, and fully deterministic: examples are
// read in the order given (callers sort them for reproducibility) and no
// randomness enters anywhere, so training the same examples twice produces
// bit-identical weights.
//
// This is brief §6 level 4's "logistic regression trained on Seed A ground
// truth only." Training itself never touches a ruleset or a live database —
// it is a pure function over labelled examples — so the weights it produces
// can be reviewed, copied into a ruleset file, and activated through the
// same audited `ctl ruleset activate` path as any other financial rule.
func TrainLogisticRegression(examples []TrainingExample, epochs int, learningRate float64) ruleset.Level4Config {
	weights := make(map[string]float64, len(FeatureNames))
	var bias float64

	n := float64(len(examples))
	if n == 0 {
		return ruleset.Level4Config{Weights: weights}
	}

	for epoch := 0; epoch < epochs; epoch++ {
		gradW := make(map[string]float64, len(FeatureNames))
		var gradB float64

		for _, ex := range examples {
			z := bias
			for _, f := range FeatureNames {
				z += weights[f] * ex.Features[f]
			}
			pred := sigmoid(z)
			errTerm := pred - ex.Label
			for _, f := range FeatureNames {
				gradW[f] += errTerm * ex.Features[f]
			}
			gradB += errTerm
		}

		for _, f := range FeatureNames {
			weights[f] -= learningRate * gradW[f] / n
		}
		bias -= learningRate * gradB / n
	}

	return ruleset.Level4Config{Weights: weights, Bias: bias}
}

// Evaluate reports how a model's scores separate the given labelled
// examples: precision and recall at the given threshold, and the count of
// examples scored. This is brief §9's probable-match precision/recall,
// computed against whatever example set the caller supplies — Seed A during
// training, and Seed A or B during evaluation.
type EvalResult struct {
	Threshold      float64
	TruePositives  int
	FalsePositives int
	FalseNegatives int
	TrueNegatives  int
}

func (r EvalResult) Precision() float64 {
	if r.TruePositives+r.FalsePositives == 0 {
		return 0
	}
	return float64(r.TruePositives) / float64(r.TruePositives+r.FalsePositives)
}

func (r EvalResult) Recall() float64 {
	if r.TruePositives+r.FalseNegatives == 0 {
		return 0
	}
	return float64(r.TruePositives) / float64(r.TruePositives+r.FalseNegatives)
}

// EvaluateModel scores every example and buckets it against threshold.
func EvaluateModel(cfg ruleset.Level4Config, examples []TrainingExample, threshold float64) EvalResult {
	res := EvalResult{Threshold: threshold}
	for _, ex := range examples {
		s, _ := score(cfg, ex.Features)
		predicted := s >= threshold
		actual := ex.Label >= 0.5
		switch {
		case predicted && actual:
			res.TruePositives++
		case predicted && !actual:
			res.FalsePositives++
		case !predicted && actual:
			res.FalseNegatives++
		default:
			res.TrueNegatives++
		}
	}
	return res
}
