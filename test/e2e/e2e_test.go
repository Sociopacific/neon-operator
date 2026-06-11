/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/test/fixtures"
	"oltp.molnett.org/neon-operator/test/utils"
)

// namespace where the project is deployed in
const namespace = "neon"

// serviceAccountName created for the project
const serviceAccountName = "neon-controller-manager"

// metricsServiceName is the name of the metrics service of the project
const metricsServiceName = "neon-controller-manager-metrics-service"

// metricsRoleBindingName is the name of the RBAC that will be created to allow get the metrics data
const metricsRoleBindingName = "neon-metrics-binding"

// leaderElectionLeaseName is the manager's LeaderElectionID from cmd/controller/main.go
const leaderElectionLeaseName = "fef20f4d.oltp.molnett.org"

var _ = Describe("Manager", Ordered, func() {
	var controllerPodName string

	// Before running the tests, set up the environment by creating the namespace,
	// enforce the baseline security policy to the namespace, installing CRDs,
	// and deploying the controller.
	BeforeAll(func() {
		By("creating manager namespace")
		cmd := exec.Command("kubectl", "create", "ns", namespace, "--dry-run=client", "-o", "yaml")
		namespaceManifest, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to generate namespace manifest")

		cmd = exec.Command("kubectl", "apply", "-f", "-")
		cmd.Stdin = strings.NewReader(namespaceManifest)
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to apply namespace")

		By("labeling the namespace to enforce the baseline security policy")
		cmd = exec.Command("kubectl", "label", "--overwrite", "ns", namespace,
			"pod-security.kubernetes.io/enforce=baseline")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to label namespace with baseline policy")

		By("installing CRDs")
		cmd = exec.Command("make", "install")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to install CRDs")

		By("deploying the controller-manager")
		cmd = exec.Command(
			"make",
			"deploy",
			fmt.Sprintf("IMG_OPERATOR=%s", projectImage),
		)
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to deploy the controller-manager")

		// A previous run's operator pod may still be running — on the BYO stand, or on a leftover
		// ephemeral cluster whose teardown trap never fired. `kind load` replaces the image under
		// the same tag without restarting anything, and an unchanged Deployment spec triggers no
		// rollout — the suite would silently test stale code. Force a fresh pod in every mode
		// (on a truly fresh cluster this costs one extra pod cycle).
		By("restarting the controller-manager to pick up the freshly loaded image")
		cmd = exec.Command("kubectl", "rollout", "restart", "deployment",
			"-n", namespace, "-l", "control-plane=controller-manager")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to restart the controller-manager")

		cmd = exec.Command("kubectl", "rollout", "status", "deployment",
			"-n", namespace, "-l", "control-plane=controller-manager", "--timeout=2m")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "controller-manager rollout did not complete")

		// The previous leader exits without releasing the lease (LeaderElectionReleaseOnCancel is
		// off), so the fresh pod can sit pre-leadership — controllers not started, reconcile
		// metrics absent — for up to the lease duration. Wait until the new pod holds the lease
		// (instant when there is no competing holder).
		By("waiting for the restarted controller-manager to acquire the leader lease")
		Eventually(func(g Gomega) {
			out, err := utils.Run(exec.Command("kubectl", "get", "pods",
				"-l", "control-plane=controller-manager",
				"-o", "go-template={{ range .items }}"+
					"{{ if not .metadata.deletionTimestamp }}"+
					"{{ .metadata.name }}"+
					"{{ \"\\n\" }}{{ end }}{{ end }}",
				"-n", namespace))
			g.Expect(err).NotTo(HaveOccurred())
			podNames := utils.GetNonEmptyLines(out)
			g.Expect(podNames).To(HaveLen(1), "expected exactly 1 non-terminating controller pod")

			holder, err := utils.Run(exec.Command("kubectl", "get", "lease", leaderElectionLeaseName,
				"-n", namespace, "-o", "jsonpath={.spec.holderIdentity}"))
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(holder).To(HavePrefix(podNames[0]+"_"), "lease still held by %q", holder)
		}, 2*time.Minute, 2*time.Second).Should(Succeed())
	})

	// After all tests have been executed, clean up what the suite itself created. The lifecycle CRs
	// are always deleted (bottom-up, while the operator is still running) so a persistent BYO stand
	// stays re-runnable; the operator, CRDs, namespace and stand infra are torn down only in
	// ephemeral mode — on a BYO cluster they are shared state and stay in place.
	AfterAll(func() {
		By("cleaning up the curl pod for metrics")
		cmd := exec.Command("kubectl", "delete", "pod", "curl-metrics", "-n", namespace, "--ignore-not-found", "--wait=false")
		_, _ = utils.Run(cmd)

		By("cleaning up the metrics ClusterRoleBinding")
		cmd = exec.Command("kubectl", "delete", "clusterrolebinding", metricsRoleBindingName, "--ignore-not-found")
		_, _ = utils.Run(cmd)

		By("deleting lifecycle custom resources bottom-up")
		deleteLifecycleCRs(namespace)
		waitLifecycleChildrenGone(context.Background(), newE2EClient(), namespace)
		deleteLifecyclePVCs(namespace)

		if byoCluster {
			By("BYO cluster: leaving the operator, CRDs, namespace and stand infra in place")
			return
		}

		By("undeploying the controller-manager")
		cmdCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		cmd = exec.CommandContext(cmdCtx, "make", "undeploy", "ignore-not-found=true")
		_, _ = utils.Run(cmd)
		cancel()

		By("uninstalling CRDs")
		cmd = exec.Command("make", "uninstall", "ignore-not-found=true")
		_, _ = utils.Run(cmd)

		By("removing manager namespace")
		cmd = exec.Command("kubectl", "delete", "ns", namespace, "--ignore-not-found", "--wait=false")
		_, _ = utils.Run(cmd)
	})

	// After each test, check for failures and collect logs, events,
	// and pod descriptions for debugging.
	AfterEach(func() {
		specReport := CurrentSpecReport()
		if specReport.Failed() {
			By("Fetching controller manager pod logs")
			cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
			controllerLogs, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Controller logs:\n %s", controllerLogs)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Controller logs: %s", err)
			}

			By("Fetching Kubernetes events")
			cmd = exec.Command("kubectl", "get", "events", "-n", namespace, "--sort-by=.lastTimestamp")
			eventsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Kubernetes events:\n%s", eventsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Kubernetes events: %s", err)
			}

			By("Fetching curl-metrics logs")
			cmd = exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
			metricsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Metrics logs:\n %s", metricsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get curl-metrics logs: %s", err)
			}

			By("Fetching controller manager pod description")
			cmd = exec.Command("kubectl", "describe", "pod", controllerPodName, "-n", namespace)
			podDescription, err := utils.Run(cmd)
			if err == nil {
				fmt.Println("Pod description:\n", podDescription)
			} else {
				fmt.Println("Failed to describe controller pod")
			}
		}
	})

	SetDefaultEventuallyTimeout(2 * time.Minute)
	SetDefaultEventuallyPollingInterval(time.Second)

	Context("Manager", func() {
		It("should run successfully", func() {
			By("validating that the controller-manager pod is running as expected")
			verifyControllerUp := func(g Gomega) {
				// Get the name of the controller-manager pod
				cmd := exec.Command("kubectl", "get",
					"pods", "-l", "control-plane=controller-manager",
					"-o", "go-template={{ range .items }}"+
						"{{ if not .metadata.deletionTimestamp }}"+
						"{{ .metadata.name }}"+
						"{{ \"\\n\" }}{{ end }}{{ end }}",
					"-n", namespace,
				)

				podOutput, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred(), "Failed to retrieve controller-manager pod information")
				podNames := utils.GetNonEmptyLines(podOutput)
				g.Expect(podNames).To(HaveLen(1), "expected 1 controller pod running")
				controllerPodName = podNames[0]
				g.Expect(controllerPodName).To(ContainSubstring("controller-manager"))

				// Validate the pod's status
				cmd = exec.Command("kubectl", "get",
					"pods", controllerPodName, "-o", "jsonpath={.status.phase}",
					"-n", namespace,
				)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Running"), "Incorrect controller-manager pod status")
			}
			Eventually(verifyControllerUp).Should(Succeed())
		})

		It("should ensure the metrics endpoint is serving metrics", func() {
			By("creating a ClusterRoleBinding for the service account to allow access to metrics")
			// delete-then-create keeps this idempotent: a hard-killed previous run skips AfterAll
			// and would otherwise leave the binding behind, failing the next run on AlreadyExists.
			cmd := exec.Command("kubectl", "delete", "clusterrolebinding", metricsRoleBindingName, "--ignore-not-found")
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to clean up leftover ClusterRoleBinding")
			cmd = exec.Command("kubectl", "create", "clusterrolebinding", metricsRoleBindingName,
				"--clusterrole=neon-metrics-reader",
				fmt.Sprintf("--serviceaccount=%s:%s", namespace, serviceAccountName),
			)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create ClusterRoleBinding")

			By("validating that the metrics service is available")
			cmd = exec.Command("kubectl", "get", "service", metricsServiceName, "-n", namespace)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Metrics service should exist")

			By("getting the service account token")
			token, err := serviceAccountToken()
			Expect(err).NotTo(HaveOccurred())
			Expect(token).NotTo(BeEmpty())

			By("waiting for the metrics endpoint to be ready")
			verifyMetricsEndpointReady := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "endpoints", metricsServiceName, "-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(ContainSubstring("8443"), "Metrics endpoint is not ready")
			}
			Eventually(verifyMetricsEndpointReady).Should(Succeed())

			By("verifying that the controller manager is serving the metrics server")
			verifyMetricsServerStarted := func(g Gomega) {
				cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(ContainSubstring("controller-runtime.metrics\tServing metrics server"),
					"Metrics server not yet started")
			}
			Eventually(verifyMetricsServerStarted).Should(Succeed())

			By("creating the curl-metrics pod to access the metrics endpoint")
			cmd = exec.Command("kubectl", "delete", "pod", "curl-metrics", "-n", namespace, "--ignore-not-found")
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to clean up leftover curl-metrics pod")
			// The trailing dot in the URL makes the name absolute: with ndots:5 a 4-dot FQDN goes
			// through the pod's search list first, and a wildcard-resolving host search domain
			// (e.g. Cloudflare-proxied *.rollout.bot on the dev host) hijacks it to a public IP.
			cmd = exec.Command("kubectl", "run", "curl-metrics", "--restart=Never",
				"--namespace", namespace,
				"--image=curlimages/curl:latest",
				"--overrides",
				fmt.Sprintf(`{
					"spec": {
						"containers": [{
							"name": "curl",
							"image": "curlimages/curl:latest",
							"command": ["/bin/sh", "-c"],
							"args": ["curl -v -k -H 'Authorization: Bearer %s' https://%s.%s.svc.cluster.local.:8443/metrics"],
							"securityContext": {
								"readOnlyRootFilesystem": true,
								"allowPrivilegeEscalation": false,
								"capabilities": {
									"drop": ["ALL"]
								},
								"runAsNonRoot": true,
								"runAsUser": 1000,
								"seccompProfile": {
									"type": "RuntimeDefault"
								}
							}
						}],
						"serviceAccountName": "%s"
					}
				}`, token, metricsServiceName, namespace, serviceAccountName))
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create curl-metrics pod")

			By("waiting for the curl-metrics pod to complete.")
			verifyCurlUp := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pods", "curl-metrics",
					"-o", "jsonpath={.status.phase}",
					"-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Succeeded"), "curl pod in wrong status")
			}
			Eventually(verifyCurlUp, 5*time.Minute).Should(Succeed())

			By("getting the metrics by checking curl-metrics logs")
			metricsOutput := getMetricsOutput()
			Expect(metricsOutput).To(ContainSubstring(
				"controller_runtime_reconcile_total",
			))
		})

		// +kubebuilder:scaffold:e2e-webhooks-checks
	})

	Context("Neon Lifecycle", func() {
		AfterEach(func() {
			if CurrentSpecReport().Failed() {
				dumpLifecycleDiagnostics(namespace)
			}
		})

		It("reconciles Cluster, Project, and Branch and accepts SELECT 1", func() {
			ctx := context.Background()
			cli := newE2EClient()

			By("checking the stand's remote state belongs to this image era")
			assertImageEra(namespace)

			// Converge from a dirty start: if a previous run was hard-killed (go-test timeout,
			// SIGKILL, host crash), its AfterAll never ran and the CRs below would hit
			// AlreadyExists. Deleting leftovers first makes the suite self-healing on the stand.
			By("pre-cleaning lifecycle leftovers from any hard-killed previous run")
			deleteLifecycleCRs(namespace)
			waitLifecycleChildrenGone(ctx, cli, namespace)
			deleteLifecyclePVCs(namespace)

			By("applying the stand infra manifests (Garage, storcon Postgres, secrets)")
			createInfra()
			waitForDeploymentAvailable(ctx, cli, namespace, lifecycleStorageDBName, lifecycleAvailableTimeout)
			waitForDeploymentAvailable(ctx, cli, namespace, lifecycleGarageName, lifecycleAvailableTimeout)

			By("asserting the Garage bucket exists")
			ensureGarageBucket(namespace)

			By("creating Cluster pinned to the gate images")
			cluster := fixtures.NewCluster(lifecycleClusterName, namespace)
			cluster.Spec.NeonImage = e2eNeonImage
			cluster.Spec.ComputeImage = e2eComputeImageTemplate
			Expect(cli.Create(ctx, cluster)).To(Succeed())
			waitForCRAvailable(ctx, cli, cluster)

			By("creating Pageserver and Safekeepers")
			pageserver := fixtures.NewPageserver(lifecyclePageserverName, namespace, lifecycleClusterName, lifecyclePageserverID)
			Expect(cli.Create(ctx, pageserver)).To(Succeed())
			safekeepers := make([]*neonv1alpha1.Safekeeper, 0, len(lifecycleSafekeeperIDs))
			for _, id := range lifecycleSafekeeperIDs {
				sk := fixtures.NewSafekeeper(fmt.Sprintf("safekeeper-e2e-%d", id), namespace, lifecycleClusterName, id)
				Expect(cli.Create(ctx, sk)).To(Succeed())
				safekeepers = append(safekeepers, sk)
			}
			waitForCRAvailable(ctx, cli, pageserver)
			for _, sk := range safekeepers {
				waitForCRAvailable(ctx, cli, sk)
			}

			By("creating Project")
			project := fixtures.NewProject(lifecycleProjectName, namespace, lifecycleClusterName)
			Expect(cli.Create(ctx, project)).To(Succeed())
			waitForCRAvailable(ctx, cli, project)

			By("creating Branch")
			branch := fixtures.NewBranch(lifecycleBranchName, namespace, lifecycleProjectName)
			Expect(cli.Create(ctx, branch)).To(Succeed())
			waitForCRAvailable(ctx, cli, branch)

			By("waiting for compute pod readiness")
			podName := waitForComputePodReady(ctx, cli, namespace, lifecycleBranchName)

			By("running SELECT 1 against the compute pod")
			execSelectOne(namespace, podName)

			By("verifying every Neon component pod runs the expected gate image")
			assertLifecycleImages(ctx, cli, namespace)

			By("recording the image era of the stand's remote state")
			recordImageEra(namespace)
		})
	})
})

// serviceAccountToken returns a token for the specified service account in the given namespace.
// It uses the Kubernetes TokenRequest API to generate a token by directly sending a request
// and parsing the resulting token from the API response.
func serviceAccountToken() (string, error) {
	const tokenRequestRawString = `{
		"apiVersion": "authentication.k8s.io/v1",
		"kind": "TokenRequest"
	}`

	// Temporary file to store the token request
	secretName := fmt.Sprintf("%s-token-request", serviceAccountName)
	tokenRequestFile := filepath.Join("/tmp", secretName)
	err := os.WriteFile(tokenRequestFile, []byte(tokenRequestRawString), os.FileMode(0o644))
	if err != nil {
		return "", err
	}

	var out string
	verifyTokenCreation := func(g Gomega) {
		// Execute kubectl command to create the token
		cmd := exec.Command("kubectl", "create", "--raw", fmt.Sprintf(
			"/api/v1/namespaces/%s/serviceaccounts/%s/token",
			namespace,
			serviceAccountName,
		), "-f", tokenRequestFile)

		output, err := cmd.CombinedOutput()
		g.Expect(err).NotTo(HaveOccurred())

		// Parse the JSON output to extract the token
		var token tokenRequest
		err = json.Unmarshal(output, &token)
		g.Expect(err).NotTo(HaveOccurred())

		out = token.Status.Token
	}
	Eventually(verifyTokenCreation).Should(Succeed())

	return out, err
}

// getMetricsOutput retrieves and returns the logs from the curl pod used to access the metrics endpoint.
func getMetricsOutput() string {
	By("getting the curl-metrics logs")
	cmd := exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
	metricsOutput, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), "Failed to retrieve logs from curl pod")
	Expect(metricsOutput).To(ContainSubstring("< HTTP/1.1 200 OK"))
	return metricsOutput
}

// tokenRequest is a simplified representation of the Kubernetes TokenRequest API response,
// containing only the token field that we need to extract.
type tokenRequest struct {
	Status struct {
		Token string `json:"token"`
	} `json:"status"`
}
