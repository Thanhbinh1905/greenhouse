package engine

// These records remain readable so older persisted run state can be loaded.
type ShardReview struct {
	Planner  string        `json:"planner"`
	Head     string        `json:"head,omitempty"`
	Shards   []ReviewShard `json:"shards,omitempty"`
	Boundary *ShardResult  `json:"boundary,omitempty"`
}

type ReviewShard struct {
	Name    string   `json:"name"`
	Summary string   `json:"summary"`
	Paths   []string `json:"paths"`
	ShardResult
}

type ShardResult struct {
	Status       string            `json:"status"`
	Executions   []string          `json:"executions,omitempty"`
	InputDigests map[string]string `json:"input_digests,omitempty"`
	Result       *Verdict          `json:"result,omitempty"`
	Usage        TokenUsage        `json:"usage"`
}
