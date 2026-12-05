package security

import "testing"

func TestAIAnalystBaseRoles(t *testing.T) {
	for _, role := range []string{"admin", "analyst", "operator", "employee"} {
		want := role == "admin" || role == "analyst"
		if got := AllowRequest(role, "POST", "/api/analytics/assistant"); got != want {
			t.Fatalf("role %s got=%v want=%v", role, got, want)
		}
	}
}
