package security

import "testing"

func TestDigitalTwinBaseRoles(t *testing.T) {
	for _, role := range []string{"admin", "analyst", "operator", "employee"} {
		want := role == "admin" || role == "analyst"
		if got := AllowRequest(role, "GET", "/api/analytics/digital-twin"); got != want {
			t.Fatalf("role %s got=%v want=%v", role, got, want)
		}
	}
}
