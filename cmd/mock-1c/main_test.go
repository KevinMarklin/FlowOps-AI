package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"flowops-ai/internal/onec"
)

func TestMock1CMetadataCompatibleWithOneCClient(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/odata/standard.odata/$metadata", nil)
	newHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	sets, err := onec.EntitySets(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("onec.EntitySets failed: %v", err)
	}
	if len(sets) != 2 || sets[0] != "Catalog_Сотрудники" || sets[1] != "Catalog_Подразделения" {
		t.Fatalf("unexpected entity sets: %v", sets)
	}
}

func TestMock1CCatalogsPaginationAndFilter(t *testing.T) {
	h := newHandler()

	// Full employees list
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/odata/standard.odata/"+url.PathEscape("Catalog_Сотрудники"), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("employees status=%d", rec.Code)
	}
	var empResp struct {
		Value []employeeRecord `json:"value"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empResp); err != nil {
		t.Fatalf("decode employees: %v", err)
	}
	if len(empResp.Value) != 10 {
		t.Fatalf("expected 10 employees, got %d", len(empResp.Value))
	}

	// $skip and $top
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/odata/standard.odata/"+url.PathEscape("Catalog_Сотрудники")+"?$skip=2&$top=3", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("paged status=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empResp); err != nil || len(empResp.Value) != 3 || empResp.Value[0].Email != "analyst@fa.demo" {
		t.Fatalf("unexpected paged response: err=%v items=%v", err, empResp.Value)
	}

	// $filter substring matching
	q := url.Values{}
	q.Set("$filter", "substringof('operator@fa.demo', Email)")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/odata/standard.odata/"+url.PathEscape("Catalog_Сотрудники")+"?"+q.Encode(), nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &empResp); err != nil || len(empResp.Value) != 1 || empResp.Value[0].Email != "operator@fa.demo" {
		t.Fatalf("unexpected filtered response: err=%v items=%v", err, empResp.Value)
	}

	// Departments catalog
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/odata/standard.odata/"+url.PathEscape("Catalog_Подразделения"), nil))
	var deptResp struct {
		Value []departmentRecord `json:"value"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &deptResp) != nil || len(deptResp.Value) != 5 {
		t.Fatalf("unexpected departments response: status=%d count=%d", rec.Code, len(deptResp.Value))
	}

	// Healthz
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status=%d", rec.Code)
	}
}
