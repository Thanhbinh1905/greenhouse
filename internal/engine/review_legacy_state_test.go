package engine

import (
	"encoding/json"
	"testing"
)

func TestLegacyShardStateStillLoads(t *testing.T) {
	var execution Execution
	data := []byte(`{"shards":{"planner":"planned","head":"head","shards":[{"name":"old","summary":"legacy","paths":["a.go"],"status":"clean-review","result":{"head":"head","verdict":"clean","coverage":["a.go"],"findings":[]},"usage":{"model_calls":1}}],"boundary":{"status":"clean-review"}}}`)
	if err := json.Unmarshal(data, &execution); err != nil {
		t.Fatal(err)
	}
	if execution.Shards == nil || execution.Shards.Planner != "planned" || len(execution.Shards.Shards) != 1 || execution.Shards.Shards[0].Paths[0] != "a.go" {
		t.Fatalf("legacy shard state = %+v", execution.Shards)
	}
}
