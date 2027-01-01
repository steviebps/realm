package realm

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// conformance mirrors sdk/conformance/evaluation.json, the evaluation cases
// every realm SDK must agree on.
type conformance struct {
	Buckets []struct {
		Seed   string  `json:"seed"`
		Key    string  `json:"key"`
		Bucket float64 `json:"bucket"`
	} `json:"buckets"`
	Scaled []struct {
		Hash   string  `json:"hash"`
		Bucket float64 `json:"bucket"`
	} `json:"scaled"`
	Semver []struct {
		Op      Operator `json:"op"`
		Bound   string   `json:"bound"`
		Version string   `json:"version"`
		Match   bool     `json:"match"`
	} `json:"semver"`
	Cases []struct {
		Name     string            `json:"name"`
		Defaults map[string]string `json:"defaults"`
		Chamber  Chamber           `json:"chamber"`
		Contexts []struct {
			// Now is the time to evaluate schedules at; when absent, the
			// case has no schedules.
			Now     time.Time `json:"now"`
			Context struct {
				Key        string            `json:"key"`
				Attributes map[string]string `json:"attributes"`
			} `json:"context"`
			Expect map[string]json.RawMessage `json:"expect"`
			// Rules, when present, names the rule that serves each flag.
			Rules map[string]string `json:"rules"`
			// NextChange, when present, is the next time a schedule starts
			// or ends after Now, or null when none does.
			NextChange json.RawMessage `json:"nextChange"`
		} `json:"contexts"`
	} `json:"cases"`
	// Refused holds chambers every SDK must refuse to read.
	Refused []struct {
		Name    string          `json:"name"`
		Chamber json.RawMessage `json:"chamber"`
	} `json:"refused"`
}

// loadConformance reads sdk/conformance/evaluation.json.
func loadConformance(t *testing.T) conformance {
	t.Helper()
	b, err := os.ReadFile("../sdk/conformance/evaluation.json")
	if err != nil {
		t.Fatal(err)
	}
	var c conformance
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConformance(t *testing.T) {
	c := loadConformance(t)

	t.Run("buckets", func(t *testing.T) {
		for _, tt := range c.Buckets {
			if got := bucket(tt.Seed, tt.Key); got != tt.Bucket {
				t.Errorf("bucket(%q, %q) = %v, want %v", tt.Seed, tt.Key, got, tt.Bucket)
			}
		}
	})

	t.Run("scaled", func(t *testing.T) {
		for _, tt := range c.Scaled {
			v, err := strconv.ParseUint(tt.Hash, 16, 60)
			if err != nil {
				t.Fatal(err)
			}
			if got := scaleBucket(v); got != tt.Bucket {
				t.Errorf("scaleBucket(0x%s) = %v, want %v", tt.Hash, got, tt.Bucket)
			}
		}
	})

	t.Run("semver", func(t *testing.T) {
		for _, tt := range c.Semver {
			cl := &Clause{Attribute: VersionAttribute, Op: tt.Op, Values: []string{tt.Bound}}
			if err := cl.validate(); err != nil {
				t.Fatalf("%s %s: %v", tt.Op, tt.Bound, err)
			}
			ec := EvaluationContext{Attributes: map[string]string{VersionAttribute: tt.Version}}
			if got := cl.Matches(ec); got != tt.Match {
				t.Errorf("%q %s %q = %v, want %v", tt.Version, tt.Op, tt.Bound, got, tt.Match)
			}
		}
	})

	t.Run("refused", func(t *testing.T) {
		if len(c.Refused) == 0 {
			t.Fatal("no refused chambers")
		}
		for _, tt := range c.Refused {
			var ch Chamber
			if err := json.Unmarshal(tt.Chamber, &ch); err == nil {
				t.Errorf("%s: read without an error", tt.Name)
			}
		}
	})

	type served struct {
		key  string
		flag EvaluatedFlag
	}
	for _, tc := range c.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			evaluator := NewEvaluator(&tc.Chamber, func(key string, f EvaluatedFlag) served { return served{key, f} })
			for i, cc := range tc.Contexts {
				ec := EvaluationContext{Key: cc.Context.Key, Attributes: cc.Context.Attributes}.withDefaults(tc.Defaults)
				ec.at = cc.Now
				got, next := tc.Chamber.Evaluate(ec)
				if len(got) != len(cc.Expect) {
					t.Errorf("context %d: evaluated %d flags, want %d", i, len(got), len(cc.Expect))
				}
				for key, raw := range cc.Expect {
					var want, have any
					_ = json.Unmarshal(raw, &want)
					value, _ := json.Marshal(got[key].Value)
					_ = json.Unmarshal(value, &have)
					if !reflect.DeepEqual(have, want) {
						t.Errorf("context %d: %s = %s, want %s", i, key, value, raw)
					}
				}
				for key, want := range cc.Rules {
					if have := got[key].Rule(); have != want {
						t.Errorf("context %d: %s is served by rule %q, want %q", i, key, have, want)
					}
				}
				values, evaluatorNext := evaluator.Append(nil, ec)
				if len(values) != len(got) || !evaluatorNext.Equal(next) {
					t.Errorf("context %d: an Evaluator serves %d flags until %v, want %d until %v", i, len(values), evaluatorNext, len(got), next)
				}
				for _, v := range values {
					if !reflect.DeepEqual(v.flag, got[v.key]) {
						t.Errorf("context %d: an Evaluator serves %s %+v, want %+v", i, v.key, v.flag, got[v.key])
					}
				}
				if cc.NextChange != nil {
					var want time.Time // zero for null
					if err := json.Unmarshal(cc.NextChange, &want); err != nil {
						t.Fatal(err)
					}
					if !next.Equal(want) {
						t.Errorf("context %d: next change at %v, want %s", i, next, cc.NextChange)
					}
				}
			}
		})
	}
}
