package workflows

import (
	"encoding/json"
	"testing"
)

func FuzzDefinitionGraph(f *testing.F) {
	f.Add([]byte(`{"id":"test","name":"Test","timeout_minutes":60,"nodes":[{"id":"start","kind":"start"},{"id":"end","kind":"end","after":["start"]}]}`))
	f.Add([]byte(`{"id":"test","name":"Test","timeout_minutes":60,"nodes":[{"id":"start","kind":"start"},{"id":"x","kind":"task","after":["x"]},{"id":"end","kind":"end","after":["x"]}]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 32000 {
			return
		}
		var d Definition
		if json.Unmarshal(raw, &d) != nil || d.Validate(nil) != nil {
			return
		}
		// Independently verify acyclicity using Kahn's algorithm, unlike the
		// validator's DFS; an accepted graph cannot leave cyclic components.
		indegree := map[string]int{}
		edges := map[string][]string{}
		for _, n := range d.Nodes {
			if n.Kind == "http" {
				t.Fatal("HTTP accepted without endpoint validator")
			}
			indegree[n.ID] = len(n.After)
			for _, parent := range n.After {
				edges[parent] = append(edges[parent], n.ID)
			}
		}
		queue := []string{}
		for id, n := range indegree {
			if n == 0 {
				queue = append(queue, id)
			}
		}
		visited := 0
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			visited++
			for _, next := range edges[id] {
				indegree[next]--
				if indegree[next] == 0 {
					queue = append(queue, next)
				}
			}
		}
		if visited != len(d.Nodes) {
			t.Fatal("cyclic graph accepted")
		}
	})
}
