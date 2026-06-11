package controlplane

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"oltp.molnett.org/neon-operator/specs/compute"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func addRoutes(
	mux *http.ServeMux,
	log *slog.Logger,
	k8sClient client.Client,
	computeBaseURL string,
	stub *StubConfig,
) {
	// метод-констрейнты: storcon шлёт PUT (пин compute_hook.rs:675), compute_ctl — GET
	mux.Handle("GET /compute/api/v2/computes/{compute_id}/spec", logRequests(log, handleComputeSpec(log, k8sClient)))
	mux.Handle("GET /healthz", logRequests(log, handleHealthCheck()))
	mux.Handle("GET /readyz", logRequests(log, handleHealthCheck()))
	mux.Handle("PUT /notify-attach", logRequests(log, notifyAttach(log, k8sClient, computeBaseURL)))
	mux.Handle("PUT /notify-safekeepers", logRequests(log, notifySafekeepers(log, k8sClient, computeBaseURL)))

	// fixture-режим (RFC v1.16 E.1): маршруты немодифицированного прокси; nil = выключено
	if stub != nil {
		addStubRoutes(mux, log, stub)
	}
}

// addStubRoutes регистрирует только fixture-маршруты прокси (RFC v1.16 E.1). Вынесено отдельно,
// чтобы NewStubServer мог поднять их без k8s-зависимых spec/notify-маршрутов.
func addStubRoutes(mux *http.ServeMux, log *slog.Logger, stub *StubConfig) {
	mux.Handle("GET /get_endpoint_access_control",
		logRequests(log, requireBearer(stub.BearerToken, handleGetEndpointAccessControl(log, stub))))
	mux.Handle("GET /wake_compute",
		logRequests(log, requireBearer(stub.BearerToken, handleWakeCompute(log, stub))))
	mux.Handle("GET /endpoints/{endpoint}/jwks",
		logRequests(log, requireBearer(stub.BearerToken, handleEndpointJWKS(log, stub))))
}

// NewStubServer returns an http.Handler serving ONLY the fixture-mode CP-API routes the unmodified
// proxy calls (RFC v1.16 E.1) — no k8s client required. The contract-test harness (test/contract)
// and 4.2's live CP-API both build on this; the in-cluster operator uses the full addRoutes path.
func NewStubServer(log *slog.Logger, stub *StubConfig) http.Handler {
	mux := http.NewServeMux()
	addStubRoutes(mux, log, stub)
	return mux
}

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		wrapped := &responseWriter{ResponseWriter: w, status: http.StatusOK}

		next.ServeHTTP(wrapped, r)

		log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", wrapped.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote_addr", r.RemoteAddr,
			"user_agent", r.UserAgent(),
		)
	})
}

func handleHealthCheck() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func handleComputeSpec(log *slog.Logger, k8sClient client.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		computeID := r.PathValue("compute_id")

		spec, err := compute.GenerateComputeSpec(r.Context(), log, k8sClient, nil, computeID)
		if err != nil {
			log.Error("Failed to generate compute spec", "computeID", computeID, "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		err = encode(w, r, http.StatusOK, spec)
		if err != nil {
			log.Error("Failed to encode compute spec", "computeID", computeID, "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	})
}

func notifyAttach(log *slog.Logger, k8sClient client.Client, computeBaseURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := r.Body.Close(); err != nil {
				log.Error("Failed to close request body", "error", err)
			}
		}()
		ctx := r.Context()
		var failcount int

		// Read full body
		body, err := io.ReadAll(r.Body)
		if err != nil {
			log.Error("Failed to read request body", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		log.Info("Received notify attach request", "request", string(body))

		var actualRequest compute.ComputeHookNotifyRequest
		err = json.Unmarshal(body, &actualRequest)
		if err != nil {
			log.Error("Failed to Unmarshal the request", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		// Find deployments for the tenant
		deployments, err := compute.FindTenantDeployments(ctx, k8sClient, actualRequest.TenantID)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			log.Error("Failed to find tenant deployments", "error", err)
			return
		}
		if len(deployments.Items) == 0 {
			log.Warn("TenantID not found in any deployment labels", "tenantID", actualRequest.TenantID)
			w.WriteHeader(http.StatusNotFound)
			return
		}

		// Generate compute spec using the deployment
		for _, deployment := range deployments.Items {
			if err := compute.RefreshConfiguration(ctx, log, k8sClient, actualRequest, &deployment, computeBaseURL); err != nil {
				log.Error("Failed to refresh the configuration", "deployment", deployment.Name, "error", err)
				failcount = failcount + 1
			} else {
				log.Info("Successfully refreshed configuration", "deployment", deployment.Name)
			}
		}

		if failcount > 0 {
			w.WriteHeader(http.StatusInternalServerError)
			log.Error("Failed to refresh configuration for some deployments", "failed_count", failcount, "total_count", len(deployments.Items))
			return
		}

		w.WriteHeader(http.StatusOK)
	})
}

func notifySafekeepers(log *slog.Logger, k8sClient client.Client, computeBaseURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := r.Body.Close(); err != nil {
				log.Error("Failed to close request body", "error", err)
			}
		}()
		ctx := r.Context()

		body, err := io.ReadAll(r.Body)
		if err != nil {
			log.Error("Failed to read request body", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		log.Info("Received notify safekeepers request", "request", string(body))

		var req compute.NotifySafekeepersRequest
		if err := json.Unmarshal(body, &req); err != nil {
			log.Error("Failed to Unmarshal the request", "error", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		deployments, err := compute.FindTenantTimelineDeployments(ctx, k8sClient, req.TenantID, req.TimelineID)
		if err != nil {
			log.Error("Failed to find tenant timeline deployments", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if len(deployments.Items) == 0 {
			log.Warn("No compute deployment for tenant/timeline", "tenant_id", req.TenantID, "timeline_id", req.TimelineID)
			w.WriteHeader(http.StatusNotFound)
			return
		}

		var failcount int
		for _, deployment := range deployments.Items {
			if err := compute.RefreshSafekeepersConfiguration(ctx, log, k8sClient, req, &deployment, computeBaseURL); err != nil {
				log.Error("Failed to refresh safekeepers configuration", "deployment", deployment.Name, "error", err)
				failcount++
				continue
			}
			log.Info("Successfully refreshed safekeepers configuration", "deployment", deployment.Name)
		}

		if failcount > 0 {
			log.Error("Failed to refresh safekeepers configuration for some deployments", "failed_count", failcount, "total_count", len(deployments.Items))
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusOK)
	})
}
