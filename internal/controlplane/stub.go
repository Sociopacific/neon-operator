package controlplane

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// StubConfig enables the fixture-mode CP-API routes consumed by the UNMODIFIED Neon proxy
// (RFC v1.16 E.1). nil disables registration entirely — the operator's normal deploy is unchanged.
// This is the deliberate fixture/cluster boundary: 4.2 will feed the same handlers live data.
type StubConfig struct {
	// BearerToken, when non-empty, is required verbatim on every stub route. The proxy sends
	// --control-plane-token as an opaque Bearer string (it neither mints nor validates JWTs), so
	// string comparison implements the E.1 «Bearer» contract; JWT validation is the 4.2 evolution.
	BearerToken string                     `json:"bearerToken,omitempty"`
	Endpoints   map[string]EndpointFixture `json:"endpoints"`
}

// EndpointFixture is the static truth the stub serves for one endpoint.
type EndpointFixture struct {
	// Roles maps role name → stored SCRAM verifier
	// (`SCRAM-SHA-256$<iter>:<salt_b64>$<StoredKey_b64>:<ServerKey_b64>`).
	Roles map[string]string `json:"roles"`
	// Address is the compute host:port returned by wake_compute.
	Address string `json:"address"`
	// ServerName, when set, makes the proxy connect to compute over TLS with SAN verification
	// (SslMode::Require); empty ⇒ plaintext (SslMode::Disable) — E.6 invariant carrier.
	ServerName string `json:"serverName,omitempty"`
	// AllowedIPs entries use the proxy's IpPattern forms (exact IP / CIDR / range).
	AllowedIPs             []string `json:"allowedIPs,omitempty"`
	BlockPublicConnections bool     `json:"blockPublicConnections,omitempty"`
	BlockVPCConnections    bool     `json:"blockVPCConnections,omitempty"`
	ProjectID              string   `json:"projectID,omitempty"`
	BranchID               string   `json:"branchID,omitempty"`
	ComputeID              string   `json:"computeID,omitempty"`
	// JwksRules, when set, is served verbatim at /endpoints/{endpoint}/jwks. NOTE: this is the
	// proxy's EndpointJwksResponse `{"jwks":[{id, jwks_url, provider_name, jwt_audience,
	// role_names}]}` (pin messages.rs:408) — the proxy fetches the actual key set from `jwks_url`,
	// NOT from this response. A working JWT-path e2e therefore also needs something hosting the JWKS
	// document at jwks_url (out of 0.6 scope — flagged for the JWT-path task).
	JwksRules json.RawMessage `json:"jwksRules,omitempty"`
}

// LoadStubConfig reads and validates a StubConfig from a JSON file (--controlplane-stub-fixtures).
func LoadStubConfig(path string, log *slog.Logger) (*StubConfig, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- operator-provided fixture path
	if err != nil {
		return nil, err
	}
	var cfg StubConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(log); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate catches misconfiguration at load time instead of at proxy-runtime (BadComputeAddress /
// BadSecret deep in the auth path). role_secret is the stored SCRAM verifier — server-impersonation
// material — so an enabled stub without a Bearer token is a verifier-dump hole: refuse it.
func (s *StubConfig) Validate(log *slog.Logger) error {
	if len(s.Endpoints) == 0 {
		return fmt.Errorf("stub config has no endpoints")
	}
	if s.BearerToken == "" {
		return fmt.Errorf("stub config serves SCRAM verifiers but has no bearerToken — refuse to expose them unauthenticated")
	}
	for name, f := range s.Endpoints {
		if f.Address == "" || !strings.Contains(f.Address, ":") {
			return fmt.Errorf("endpoint %q: address must be host:port, got %q", name, f.Address)
		}
		for role, secret := range f.Roles {
			if !strings.HasPrefix(secret, "SCRAM-SHA-256$") {
				return fmt.Errorf("endpoint %q role %q: verifier must be a SCRAM-SHA-256 stored secret", name, role)
			}
		}
	}
	return nil
}

// Wire shapes — field names are the proxy's serde structs, frozen in RFC v1.16 E.1
// (pin: proxy/src/control_plane/messages.rs). Do not rename.
type accessControlResponse struct {
	RoleSecret            string   `json:"role_secret"`
	ProjectID             string   `json:"project_id,omitempty"`
	AccountID             string   `json:"account_id,omitempty"`
	AllowedIPs            []string `json:"allowed_ips,omitempty"`
	AllowedVPCEndpointIDs []string `json:"allowed_vpc_endpoint_ids,omitempty"`
	// block_* are emitted always (explicit false), not omitted: Option<bool> upstream — keep the
	// contract test surface explicit.
	BlockPublicConnections bool `json:"block_public_connections"`
	BlockVPCConnections    bool `json:"block_vpc_connections"`
}

type wakeComputeResponse struct {
	Address    string  `json:"address"`
	ServerName *string `json:"server_name,omitempty"`
	Aux        auxInfo `json:"aux"`
}

type auxInfo struct {
	EndpointID string `json:"endpoint_id"`
	ProjectID  string `json:"project_id"`
	BranchID   string `json:"branch_id"`
	ComputeID  string `json:"compute_id"`
	// snake_case enum: unknown|warm|pool_hit|pool_miss; serde(default) upstream — emit "unknown".
	ColdStartInfo string `json:"cold_start_info"`
}

// cpError mirrors ControlPlaneErrorMessage (pin messages.rs:16). CRITICAL: a bare {"error":…} 404
// has status=None → Reason::Unknown → is_not_found()==false, so the proxy does NOT take the
// «ok, no secret» path — it caches an endpoint-level CP error for 30s (poisons ALL roles). A 404
// that should mean «not found» MUST carry status.details.error_info.reason (pin
// cplane_proxy_v1.rs:162, project_info.rs:188). reason="" emits a bare error (non-not-found).
type cpError struct {
	Error  string    `json:"error"`
	Status *cpStatus `json:"status,omitempty"`
}
type cpStatus struct {
	Code    string    `json:"code"`
	Message string    `json:"message"`
	Details cpDetails `json:"details"`
}
type cpDetails struct {
	ErrorInfo *cpErrorInfo `json:"error_info,omitempty"`
}
type cpErrorInfo struct {
	Reason string `json:"reason"`
}

func writeCPError(w http.ResponseWriter, status int, msg, reason string) {
	body := cpError{Error: msg}
	if reason != "" {
		body.Status = &cpStatus{Code: reason, Message: msg, Details: cpDetails{ErrorInfo: &cpErrorInfo{Reason: reason}}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// requireBearer enforces the static token when configured.
func requireBearer(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			writeCPError(w, http.StatusUnauthorized, "invalid or missing bearer token", "")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireQuery 400s unless every named query parameter is present and non-empty. The strictness is
// deliberate: the stub doubles as the E.1 contract fixture — a proxy that stops sending a parameter
// must turn tests red, not be silently tolerated.
func requireQuery(w http.ResponseWriter, r *http.Request, names ...string) bool {
	q := r.URL.Query()
	for _, n := range names {
		if q.Get(n) == "" {
			writeCPError(w, http.StatusBadRequest, "missing query param: "+n, "")
			return false
		}
	}
	return true
}

// endpointFromEndpointish strips proxy option suffixes (`endpoint-pooler` etc. arrive verbatim);
// the stub matches fixtures on the bare endpoint id and on the full endpointish.
func (s *StubConfig) lookup(endpointish string) (EndpointFixture, bool) {
	if f, ok := s.Endpoints[endpointish]; ok {
		return f, true
	}
	bare := strings.TrimSuffix(endpointish, "-pooler")
	f, ok := s.Endpoints[bare]
	return f, ok
}

func handleGetEndpointAccessControl(log *slog.Logger, s *StubConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireQuery(w, r, "session_id", "application_name", "endpointish", "role") {
			return
		}
		endpointish := r.URL.Query().Get("endpointish")
		role := r.URL.Query().Get("role")
		f, ok := s.lookup(endpointish)
		if !ok {
			// structured reason → proxy treats as not-found (user-facing «endpoint cannot be
			// found»); a bare 404 would instead poison the endpoint cache for 30s.
			writeCPError(w, http.StatusNotFound, "endpoint cannot be found", "ENDPOINT_NOT_FOUND")
			return
		}
		// Contract (pin project_info.rs:190): unknown ROLE on a known endpoint is a SUCCESSFUL
		// response with an empty secret — NOT a 404. The proxy then mock-SCRAMs and rejects auth
		// without waking compute. Returning 404 here would diverge from the frozen E.1 behaviour.
		secret := f.Roles[role]
		log.Info("stub access-control", "endpointish", endpointish, "role", role, "role_known", secret != "")
		_ = encode(w, r, http.StatusOK, accessControlResponse{
			RoleSecret:             secret,
			ProjectID:              f.ProjectID,
			AllowedIPs:             f.AllowedIPs,
			BlockPublicConnections: f.BlockPublicConnections,
			BlockVPCConnections:    f.BlockVPCConnections,
		})
	})
}

func handleWakeCompute(log *slog.Logger, s *StubConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireQuery(w, r, "session_id", "application_name", "endpointish") {
			return
		}
		endpointish := r.URL.Query().Get("endpointish")
		f, ok := s.lookup(endpointish)
		if !ok {
			writeCPError(w, http.StatusNotFound, "endpoint cannot be found", "ENDPOINT_NOT_FOUND")
			return
		}
		var serverName *string
		if f.ServerName != "" {
			serverName = &f.ServerName
		}
		log.Info("stub wake-compute", "endpointish", endpointish, "address", f.Address)
		_ = encode(w, r, http.StatusOK, wakeComputeResponse{
			Address:    f.Address,
			ServerName: serverName,
			Aux: auxInfo{
				EndpointID:    strings.TrimSuffix(endpointish, "-pooler"),
				ProjectID:     f.ProjectID,
				BranchID:      f.BranchID,
				ComputeID:     f.ComputeID,
				ColdStartInfo: "unknown",
			},
		})
	})
}

func handleEndpointJWKS(log *slog.Logger, s *StubConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireQuery(w, r, "session_id") {
			return
		}
		endpoint := r.PathValue("endpoint")
		f, ok := s.lookup(endpoint)
		if !ok || len(f.JwksRules) == 0 {
			writeCPError(w, http.StatusNotFound, "jwks not configured for endpoint", "ENDPOINT_NOT_FOUND")
			return
		}
		log.Info("stub jwks", "endpoint", endpoint)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(f.JwksRules)
	})
}
