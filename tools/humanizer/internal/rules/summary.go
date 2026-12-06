package rules

// Summary aggregates detect findings: a total plus per-severity,
// per-category, and per-rule counts. The CLI --json output and the MCP
// tools share this type (docs/adr/0057).
type Summary struct {
	Total      int            `json:"total"`
	BySeverity map[string]int `json:"by_severity"`
	ByCategory map[string]int `json:"by_category"`
	ByRule     map[string]int `json:"by_rule"`
}

// NewSummary returns a Summary with every counter map allocated.
func NewSummary() Summary {
	return Summary{
		BySeverity: map[string]int{},
		ByCategory: map[string]int{},
		ByRule:     map[string]int{},
	}
}

// Add folds one finding's severity, category, and rule into the summary.
// Category is only counted when the finding carries one.
func (s *Summary) Add(severity, category, ruleID string) {
	s.Total++
	s.BySeverity[severity]++
	if category != "" {
		s.ByCategory[category]++
	}
	s.ByRule[ruleID]++
}

// Summarize aggregates vale findings into a Summary.
func Summarize(findings []Finding) Summary {
	s := NewSummary()
	for _, f := range findings {
		s.Add(f.Severity, f.Category, f.RuleID)
	}
	return s
}
