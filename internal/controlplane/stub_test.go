package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func stubMux(t *testing.T, cfg *StubConfig) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	addRoutes(mux, createTestLogger(), nil, "", cfg)
	return mux
}

func testStub() *StubConfig {
	return &StubConfig{
		BearerToken: "stub-token",
		Endpoints: map[string]EndpointFixture{
			"ep-test-1": {
				Roles:      map[string]string{"app": "SCRAM-SHA-256$4096:c2FsdA==$c3Q=:c3Y="},
				Address:    "127.0.0.1:54321",
				ProjectID:  "proj-1",
				BranchID:   "br-1",
				ComputeID:  "cmp-1",
				AllowedIPs: []string{"0.0.0.0/0"},
				JwksRules:  json.RawMessage(`{"jwks":[{"id":"j1","jwks_url":"https://idp.example/jwks","provider_name":"p","role_names":["app"]}]}`),
			},
			"ep-tls": {
				Roles:      map[string]string{"app": "SCRAM-SHA-256$4096:c2FsdA==$c3Q=:c3Y="},
				Address:    "10.0.0.1:5432",
				ServerName: "ep-tls.compute.internal",
			},
		},
	}
}

func get(t *testing.T, mux *http.ServeMux, path, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

const acQuery = "/get_endpoint_access_control?session_id=s1&application_name=psql&endpointish=ep-test-1&role=app"

// Формы — контракт E.1 (RFC v1.16): точные имена полей serde-структур пина.
func TestStubAccessControlShape(t *testing.T) {
	w := get(t, stubMux(t, testStub()), acQuery, "stub-token")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"role_secret", "project_id", "allowed_ips", "block_public_connections", "block_vpc_connections"} {
		if _, ok := got[key]; !ok {
			t.Errorf("отсутствует поле %q (контракт E.1)", key)
		}
	}
	if got["role_secret"] != "SCRAM-SHA-256$4096:c2FsdA==$c3Q=:c3Y=" {
		t.Errorf("role_secret=%v", got["role_secret"])
	}
	// block_* — явные bool даже при false (не omitempty)
	if v, ok := got["block_public_connections"].(bool); !ok || v {
		t.Errorf("block_public_connections=%v", got["block_public_connections"])
	}
}

func TestStubWakeComputeShape(t *testing.T) {
	mux := stubMux(t, testStub())
	w := get(t, mux, "/wake_compute?session_id=s1&application_name=psql&endpointish=ep-test-1", "stub-token")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Address    string          `json:"address"`
		ServerName json.RawMessage `json:"server_name"`
		Aux        map[string]any  `json:"aux"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Address != "127.0.0.1:54321" {
		t.Errorf("address=%q", got.Address)
	}
	if len(got.ServerName) != 0 {
		t.Errorf("server_name должен отсутствовать (plaintext-режим), got %s", got.ServerName)
	}
	for _, key := range []string{"endpoint_id", "project_id", "branch_id", "compute_id", "cold_start_info"} {
		if _, ok := got.Aux[key]; !ok {
			t.Errorf("aux: отсутствует %q", key)
		}
	}
	if got.Aux["cold_start_info"] != "unknown" {
		t.Errorf("cold_start_info=%v", got.Aux["cold_start_info"])
	}

	// TLS-вариант: server_name присутствует
	w2 := get(t, mux, "/wake_compute?session_id=s1&application_name=psql&endpointish=ep-tls", "stub-token")
	if !strings.Contains(w2.Body.String(), `"server_name":"ep-tls.compute.internal"`) {
		t.Errorf("server_name не отдан: %s", w2.Body.String())
	}
}

func TestStubBearer(t *testing.T) {
	mux := stubMux(t, testStub())
	for _, tc := range []struct {
		bearer string
		want   int
	}{{"", http.StatusUnauthorized}, {"wrong", http.StatusUnauthorized}, {"stub-token", http.StatusOK}} {
		if w := get(t, mux, acQuery, tc.bearer); w.Code != tc.want {
			t.Errorf("bearer=%q: status=%d want=%d", tc.bearer, w.Code, tc.want)
		}
	}
	// без токена в конфиге — auth выключен
	cfg := testStub()
	cfg.BearerToken = ""
	if w := get(t, stubMux(t, cfg), acQuery, ""); w.Code != http.StatusOK {
		t.Errorf("no-token config: status=%d", w.Code)
	}
}

func TestStubUnknownAndMissingParams(t *testing.T) {
	mux := stubMux(t, testStub())
	// unknown endpoint / missing params → ошибка; unknown ROLE проверяется отдельно (200+пусто).
	cases := []struct {
		path string
		want int
	}{
		{"/get_endpoint_access_control?session_id=s&application_name=a&endpointish=nope&role=app", http.StatusNotFound},
		{"/get_endpoint_access_control?session_id=s&application_name=a&role=app", http.StatusBadRequest},
		{"/wake_compute?session_id=s&application_name=a", http.StatusBadRequest},
		{"/wake_compute?session_id=s&application_name=a&endpointish=nope", http.StatusNotFound},
	}
	for _, tc := range cases {
		w := get(t, mux, tc.path, "stub-token")
		if w.Code != tc.want {
			t.Errorf("%s: status=%d want=%d", tc.path, w.Code, tc.want)
		}
		if !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s: тело без поля error: %s", tc.path, w.Body.String())
		}
	}
	// unknown endpoint 404 ОБЯЗАН нести structured reason — иначе прокси кэширует CP-ошибку на 30с
	// вместо «not found» (контракт E.1, пин cplane_proxy_v1.rs:162).
	w := get(t, mux, "/wake_compute?session_id=s&application_name=a&endpointish=nope", "stub-token")
	if !strings.Contains(w.Body.String(), `"reason":"ENDPOINT_NOT_FOUND"`) {
		t.Errorf("404 без structured reason (отравит кэш прокси): %s", w.Body.String())
	}
}

// Контракт E.1 (пин project_info.rs:190): unknown ROLE на известном endpoint — это УСПЕШНЫЙ ответ
// с пустым role_secret, НЕ 404. Иначе прокси кэширует endpoint-level CP-ошибку на 30с (отравляет
// все роли), вместо мок-SCRAM + отказа-без-wake.
func TestStubUnknownRoleEmptySecret(t *testing.T) {
	mux := stubMux(t, testStub())
	w := get(t, mux, "/get_endpoint_access_control?session_id=s&application_name=a&endpointish=ep-test-1&role=ghost", "stub-token")
	if w.Code != http.StatusOK {
		t.Fatalf("unknown role: status=%d want=200 (empty secret), body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got["role_secret"] != "" {
		t.Errorf("unknown role: role_secret=%v, ожидался пустой", got["role_secret"])
	}
}

func TestStubJWKS(t *testing.T) {
	mux := stubMux(t, testStub())
	w := get(t, mux, "/endpoints/ep-test-1/jwks?session_id=s", "stub-token")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"jwks"`) {
		t.Errorf("jwks: status=%d body=%q", w.Code, w.Body.String())
	}
	if w := get(t, mux, "/endpoints/ep-tls/jwks?session_id=s", "stub-token"); w.Code != http.StatusNotFound {
		t.Errorf("jwks без конфигурации: status=%d", w.Code)
	}
}

// Pooled-суффикс: endpointish "ep-test-1-pooler" резолвится в тот же fixture.
func TestStubPoolerSuffix(t *testing.T) {
	mux := stubMux(t, testStub())
	w := get(t, mux, "/wake_compute?session_id=s&application_name=a&endpointish=ep-test-1-pooler", "stub-token")
	if w.Code != http.StatusOK {
		t.Errorf("pooler suffix: status=%d", w.Code)
	}
}

// Метод-констрейнт: GET на PUT-маршруте — 405.
func TestNotifyMethodConstraint(t *testing.T) {
	mux := stubMux(t, testStub())
	req := httptest.NewRequest(http.MethodGet, "/notify-attach", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /notify-attach: status=%d want=405", w.Code)
	}
}

// Stub=nil — маршруты не зарегистрированы (деплой оператора без фикстур не меняется).
func TestStubDisabled(t *testing.T) {
	mux := stubMux(t, nil)
	if w := get(t, mux, acQuery, ""); w.Code != http.StatusNotFound {
		t.Errorf("nil stub: status=%d want=404", w.Code)
	}
}
