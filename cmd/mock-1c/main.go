package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type employeeRecord struct {
	RefKey      string `json:"Ref_Key"`
	Description string `json:"Description"`
	Email       string `json:"Email"`
	Department  string `json:"Department"`
	Position    string `json:"Position"`
	TabNumber   string `json:"TabNumber"`
	Building    string `json:"Building"`
}

type departmentRecord struct {
	RefKey      string `json:"Ref_Key"`
	Code        string `json:"Code"`
	Description string `json:"Description"`
	ShortName   string `json:"ShortName"`
	Head        string `json:"Head"`
	Building    string `json:"Building"`
}

const metadataXML = `<?xml version="1.0" encoding="UTF-8"?>
<edmx:Edmx Version="1.0" xmlns:edmx="http://schemas.microsoft.com/ado/2007/06/edmx">
  <edmx:DataServices m:DataServiceVersion="3.0" xmlns:m="http://schemas.microsoft.com/ado/2007/08/dataservices/metadata">
    <Schema Namespace="StandardODATA" xmlns="http://schemas.microsoft.com/ado/2009/11/edm">
      <EntityType Name="Catalog_Сотрудники">
        <Key><PropertyRef Name="Ref_Key"/></Key>
        <Property Name="Ref_Key" Type="Edm.Guid" Nullable="false"/>
        <Property Name="Description" Type="Edm.String"/>
        <Property Name="Email" Type="Edm.String"/>
        <Property Name="Department" Type="Edm.String"/>
        <Property Name="Position" Type="Edm.String"/>
        <Property Name="TabNumber" Type="Edm.String"/>
        <Property Name="Building" Type="Edm.String"/>
      </EntityType>
      <EntityType Name="Catalog_Подразделения">
        <Key><PropertyRef Name="Ref_Key"/></Key>
        <Property Name="Ref_Key" Type="Edm.Guid" Nullable="false"/>
        <Property Name="Code" Type="Edm.String"/>
        <Property Name="Description" Type="Edm.String"/>
        <Property Name="ShortName" Type="Edm.String"/>
        <Property Name="Head" Type="Edm.String"/>
        <Property Name="Building" Type="Edm.String"/>
      </EntityType>
      <EntityContainer Name="EnterpriseV8" m:IsDefaultEntityContainer="true">
        <EntitySet Name="Catalog_Сотрудники" EntityType="StandardODATA.Catalog_Сотрудники"/>
        <EntitySet Name="Catalog_Подразделения" EntityType="StandardODATA.Catalog_Подразделения"/>
      </EntityContainer>
    </Schema>
  </edmx:DataServices>
</edmx:Edmx>
`

var demoEmployees = []employeeRecord{
	{
		RefKey:      "10000000-0000-4000-8000-000000000001",
		Description: "Смирнова Анна Сергеевна",
		Email:       "student@fa.demo",
		Department:  "Деканат ФИТиАБД",
		Position:    "Обучающийся / лаборант кафедры",
		TabNumber:   "FA-2026-001",
		Building:    "ул. Щербаковская, д. 38",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000002",
		Description: "Волков Дмитрий Андреевич",
		Email:       "operator@fa.demo",
		Department:  "Дирекция цифровых технологий",
		Position:    "Ведущий инженер службы поддержки",
		TabNumber:   "FA-2026-002",
		Building:    "Ленинградский пр-т, д. 49",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000003",
		Description: "Кузнецова Елена Викторовна",
		Email:       "analyst@fa.demo",
		Department:  "Управление бухгалтерского учёта и отчётности",
		Position:    "Аналитик процессов и качества сервиса",
		TabNumber:   "FA-2026-003",
		Building:    "Ленинградский пр-т, д. 51, к. 1",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000004",
		Description: "Морозов Алексей Павлович",
		Email:       "admin@fa.demo",
		Department:  "Дирекция цифровых технологий",
		Position:    "Руководитель группы цифровых сервисов",
		TabNumber:   "FA-2026-004",
		Building:    "Ленинградский пр-т, д. 49",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000005",
		Description: "Соколов Игорь Николаевич",
		Email:       "sokolov.in@fa.demo",
		Department:  "Деканат ФИТиАБД",
		Position:    "Заведующий кафедрой анализа данных",
		TabNumber:   "FA-2026-015",
		Building:    "ул. Щербаковская, д. 38",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000006",
		Description: "Петрова Наталья Олеговна",
		Email:       "petrova.no@fa.demo",
		Department:  "Управление бухгалтерского учёта и отчётности",
		Position:    "Главный специалист по расчётам командировок",
		TabNumber:   "FA-2026-021",
		Building:    "Ленинградский пр-т, д. 51, к. 1",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000007",
		Description: "Козлов Михаил Александрович",
		Email:       "kozlov.ma@fa.demo",
		Department:  "Управление кадрового обеспечения",
		Position:    "Специалист по кадровому делопроизводству и ВУС",
		TabNumber:   "FA-2026-034",
		Building:    "Ленинградский пр-т, д. 49",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000008",
		Description: "Новикова Ольга Дмитриевна",
		Email:       "novikova.od@fa.demo",
		Department:  "Деканат ФИТиАБД",
		Position:    "Старший преподаватель",
		TabNumber:   "FA-2026-042",
		Building:    "ул. Кибальчича, д. 1",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000009",
		Description: "Фёдоров Сергей Владимирович",
		Email:       "fedorov.sv@fa.demo",
		Department:  "Хозяйственный отдел",
		Position:    "Инженер по эксплуатации зданий и аудиторий",
		TabNumber:   "FA-2026-056",
		Building:    "ул. Кибальчича, д. 1",
	},
	{
		RefKey:      "10000000-0000-4000-8000-000000000010",
		Description: "Орлова Марина Евгеньевна",
		Email:       "orlova.me@fa.demo",
		Department:  "Управление кадрового обеспечения",
		Position:    "Заместитель начальника управления",
		TabNumber:   "FA-2026-063",
		Building:    "Ленинградский пр-т, д. 49",
	},
}

var demoDepartments = []departmentRecord{
	{
		RefKey:      "20000000-0000-4000-8000-000000000001",
		Code:        "DCT",
		Description: "Дирекция цифровых технологий",
		ShortName:   "ДЦТ",
		Head:        "Морозов Алексей Павлович",
		Building:    "Ленинградский пр-т, д. 49",
	},
	{
		RefKey:      "20000000-0000-4000-8000-000000000002",
		Code:        "UKO",
		Description: "Управление кадрового обеспечения",
		ShortName:   "УКО",
		Head:        "Орлова Марина Евгеньевна",
		Building:    "Ленинградский пр-т, д. 49",
	},
	{
		RefKey:      "20000000-0000-4000-8000-000000000003",
		Code:        "UBUIO",
		Description: "Управление бухгалтерского учёта и отчётности",
		ShortName:   "УБУиО",
		Head:        "Петрова Наталья Олеговна",
		Building:    "Ленинградский пр-т, д. 51, к. 1",
	},
	{
		RefKey:      "20000000-0000-4000-8000-000000000004",
		Code:        "FITIABD",
		Description: "Деканат ФИТиАБД",
		ShortName:   "ФИТиАБД",
		Head:        "Соколов Игорь Николаевич",
		Building:    "ул. Щербаковская, д. 38",
	},
	{
		RefKey:      "20000000-0000-4000-8000-000000000005",
		Code:        "AHO",
		Description: "Хозяйственный отдел",
		ShortName:   "АХО",
		Head:        "Фёдоров Сергей Владимирович",
		Building:    "ул. Кибальчича, д. 1",
	},
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "mock-1c"})
	})
	mux.HandleFunc("GET /odata/standard.odata/$metadata", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(metadataXML))
	})
	mux.HandleFunc("GET /odata/standard.odata/Catalog_Сотрудники", func(w http.ResponseWriter, r *http.Request) {
		filter := extractFilterNeedle(r.URL.Query().Get("$filter"))
		matched := make([]employeeRecord, 0, len(demoEmployees))
		for _, rec := range demoEmployees {
			if filter == "" || matchesAny(filter, rec.RefKey, rec.Description, rec.Email, rec.Department, rec.Position, rec.TabNumber, rec.Building) {
				matched = append(matched, rec)
			}
		}
		page := paginate(matched, parseNonNegInt(r.URL.Query().Get("$skip"), 0), parseNonNegInt(r.URL.Query().Get("$top"), len(matched)))
		writeJSON(w, http.StatusOK, map[string]any{
			"odata.metadata": "/odata/standard.odata/$metadata#Catalog_Сотрудники",
			"value":          page,
		})
	})
	mux.HandleFunc("GET /odata/standard.odata/Catalog_Подразделения", func(w http.ResponseWriter, r *http.Request) {
		filter := extractFilterNeedle(r.URL.Query().Get("$filter"))
		matched := make([]departmentRecord, 0, len(demoDepartments))
		for _, rec := range demoDepartments {
			if filter == "" || matchesAny(filter, rec.RefKey, rec.Code, rec.Description, rec.ShortName, rec.Head, rec.Building) {
				matched = append(matched, rec)
			}
		}
		page := paginate(matched, parseNonNegInt(r.URL.Query().Get("$skip"), 0), parseNonNegInt(r.URL.Query().Get("$top"), len(matched)))
		writeJSON(w, http.StatusOK, map[string]any{
			"odata.metadata": "/odata/standard.odata/$metadata#Catalog_Подразделения",
			"value":          page,
		})
	})
	return mux
}

// extractFilterNeedle extracts a quoted literal from OData expressions such as
// substringof('ДЦТ', Department), contains(Description, 'Волков'), or Email eq 'admin@fa.demo',
// and falls back to the trimmed raw filter string.
func extractFilterNeedle(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if first := strings.IndexByte(raw, '\''); first >= 0 {
		rest := raw[first+1:]
		if last := strings.IndexByte(rest, '\''); last >= 0 {
			return strings.ToLower(strings.TrimSpace(rest[:last]))
		}
	}
	return strings.ToLower(raw)
}

func matchesAny(needle string, fields ...string) bool {
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), needle) {
			return true
		}
	}
	return false
}

func parseNonNegInt(raw string, fallback int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func paginate[T any](items []T, skip, top int) []T {
	if skip >= len(items) {
		return []T{}
	}
	end := skip + top
	if end > len(items) {
		end = len(items)
	}
	return items[skip:end]
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	port := strings.TrimSpace(os.Getenv("MOCK_1C_PORT"))
	if port == "" {
		port = "8085"
	}
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           newHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("mock-1c odata service started", "addr", srv.Addr)
		errCh <- srv.ListenAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("mock-1c server failed", "error", err)
			os.Exit(1)
		}
	case sig := <-sigCh:
		logger.Info("shutting down mock-1c", "signal", sig.String())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}
