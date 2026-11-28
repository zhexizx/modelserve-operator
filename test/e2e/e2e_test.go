//go:build e2e
// +build e2e

/*
Copyright 2026.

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
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/zhexizx/modelserve-operator/test/utils"
)

// namespace where the project is deployed in
const namespace = "modelserve-operator-system"

// serviceAccountName created for the project
const serviceAccountName = "modelserve-operator-controller-manager"

// metricsServiceName is the name of the metrics service of the project
const metricsServiceName = "modelserve-operator-controller-manager-metrics-service"

// metricsRoleBindingName is the name of the RBAC that will be created to allow get the metrics data
const metricsRoleBindingName = "modelserve-operator-metrics-binding"

// mdNamespace is where the ModelDeployment tests run, separate from the manager namespace
const mdNamespace = "e2e-md"

const (
	mdName         = "review-moderator"
	mdSamplePath   = "config/samples/serving_v1alpha1_modeldeployment.yaml"
	stableDepName  = mdName + "-stable"
	canaryDepName  = mdName + "-canary"
	trafficPodName = "traffic-test"
)

var _ = Describe("Manager", Ordered, func() {
	var controllerPodName string

	// Before running the tests, set up the environment by creating the namespace,
	// enforce the restricted security policy to the namespace, installing CRDs,
	// and deploying the controller.
	BeforeAll(func() {
		By("creating manager namespace")
		cmd := exec.Command("kubectl", "create", "ns", namespace)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to create namespace")

		By("labeling the namespace to enforce the restricted security policy")
		cmd = exec.Command("kubectl", "label", "--overwrite", "ns", namespace,
			"pod-security.kubernetes.io/enforce=restricted")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to label namespace with restricted policy")

		By("installing CRDs")
		cmd = exec.Command("make", "install")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to install CRDs")

		By("deploying the controller-manager")
		cmd = exec.Command("make", "deploy", fmt.Sprintf("IMG=%s", managerImage))
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to deploy the controller-manager")
	})

	// After all tests have been executed, clean up by undeploying the controller, uninstalling CRDs,
	// and deleting the namespace.
	AfterAll(func() {
		By("cleaning up the curl pod for metrics")
		cmd := exec.Command("kubectl", "delete", "pod", "curl-metrics", "-n", namespace)
		_, _ = utils.Run(cmd)

		By("cleaning up the metrics ClusterRoleBinding")
		cmd = exec.Command("kubectl", "delete", "clusterrolebinding", metricsRoleBindingName, "--ignore-not-found")
		_, _ = utils.Run(cmd)

		By("undeploying the controller-manager")
		cmd = exec.Command("make", "undeploy")
		_, _ = utils.Run(cmd)

		By("uninstalling CRDs")
		cmd = exec.Command("make", "uninstall")
		_, _ = utils.Run(cmd)

		By("removing manager namespace")
		cmd = exec.Command("kubectl", "delete", "ns", namespace)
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
				By("getting the name of the controller-manager pod")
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

				By("validating the pod's status")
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
			cmd := exec.Command("kubectl", "create", "clusterrolebinding", metricsRoleBindingName,
				"--clusterrole=modelserve-operator-metrics-reader",
				fmt.Sprintf("--serviceaccount=%s:%s", namespace, serviceAccountName),
			)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create ClusterRoleBinding")

			By("validating that the metrics service is available")
			cmd = exec.Command("kubectl", "get", "service", metricsServiceName, "-n", namespace)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Metrics service should exist")

			By("getting the service account token")
			token, err := serviceAccountToken()
			Expect(err).NotTo(HaveOccurred())
			Expect(token).NotTo(BeEmpty())

			By("ensuring the controller pod is ready")
			verifyControllerPodReady := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pod", controllerPodName, "-n", namespace,
					"-o", "jsonpath={.status.conditions[?(@.type=='Ready')].status}")
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("True"), "Controller pod not ready")
			}
			Eventually(verifyControllerPodReady, 3*time.Minute, time.Second).Should(Succeed())

			By("verifying that the controller manager is serving the metrics server")
			verifyMetricsServerStarted := func(g Gomega) {
				cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(ContainSubstring("Serving metrics server"),
					"Metrics server not yet started")
			}
			Eventually(verifyMetricsServerStarted, 3*time.Minute, time.Second).Should(Succeed())

			// +kubebuilder:scaffold:e2e-metrics-webhooks-readiness

			By("creating the curl-metrics pod to access the metrics endpoint")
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
							"args": [
								"for i in $(seq 1 30); do curl -v -k -H 'Authorization: Bearer %s' https://%s.%s.svc.cluster.local:8443/metrics && exit 0 || sleep 2; done; exit 1"
							],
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
			verifyMetricsAvailable := func(g Gomega) {
				metricsOutput, err := getMetricsOutput()
				g.Expect(err).NotTo(HaveOccurred(), "Failed to retrieve logs from curl pod")
				g.Expect(metricsOutput).NotTo(BeEmpty())
				g.Expect(metricsOutput).To(ContainSubstring("< HTTP/1.1 200 OK"))
			}
			Eventually(verifyMetricsAvailable, 2*time.Minute).Should(Succeed())
		})

		// +kubebuilder:scaffold:e2e-webhooks-checks

		// TODO: Customize the e2e test suite with scenarios specific to your project.
		// Consider applying sample/CR(s) and check their status and/or verifying
		// the reconciliation by using the metrics, i.e.:
		// metricsOutput, err := getMetricsOutput()
		// Expect(err).NotTo(HaveOccurred(), "Failed to retrieve logs from curl pod")
		// Expect(metricsOutput).To(ContainSubstring(
		//    fmt.Sprintf(`controller_runtime_reconcile_total{controller="%s",result="success"} 1`,
		//    strings.ToLower(<Kind>),
		// ))
	})

	// Runs after the Manager context, while the controller is still deployed.
	Describe("ModelDeployment", Ordered, func() {
		BeforeAll(func() {
			// No restricted PSA label: model Pods don't set a securityContext.
			By("creating the ModelDeployment namespace")
			cmd := exec.Command("kubectl", "create", "ns", mdNamespace)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create namespace")
		})

		AfterAll(func() {
			By("removing the ModelDeployment namespace")
			cmd := exec.Command("kubectl", "delete", "ns", mdNamespace, "--ignore-not-found")
			_, _ = utils.Run(cmd)
		})

		AfterEach(func() {
			if !CurrentSpecReport().Failed() {
				return
			}
			By("Fetching ModelDeployment YAML")
			cmd := exec.Command("kubectl", "get", "modeldeployment", "-n", mdNamespace, "-o", "yaml")
			if out, err := utils.Run(cmd); err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "ModelDeployments:\n%s\n", out)
			}

			By("Fetching workloads in ModelDeployment namespace")
			cmd = exec.Command("kubectl", "get", "deployments,services,pods", "-n", mdNamespace, "-o", "wide")
			if out, err := utils.Run(cmd); err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Workloads:\n%s\n", out)
			}

			By("Fetching events in ModelDeployment namespace")
			cmd = exec.Command("kubectl", "get", "events", "-n", mdNamespace, "--sort-by=.lastTimestamp")
			if out, err := utils.Run(cmd); err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Namespace events:\n%s\n", out)
			}
		})

		It("should create stable and canary deployments and a shared service", func() {
			By("applying the sample ModelDeployment")
			cmd := exec.Command("kubectl", "apply", "-f", mdSamplePath, "-n", mdNamespace)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to apply sample ModelDeployment")

			By("waiting for the ModelDeployment to become Ready")
			waitReady()

			By("verifying Deployment replicas and ModelDeployment status")
			expectDeploymentReplicas(stableDepName, 4)
			expectDeploymentReplicas(canaryDepName, 1)
			expectMDReadyReplicas(4, 1)

			By("verifying the shared Service has 5 ready endpoints")
			Eventually(func(g Gomega) {
				n, err := countReadyEndpoints()
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(n).To(Equal(5), "expected 5 ready endpoints behind Service")
			}, 30*time.Second, time.Second).Should(Succeed())
		})

		It("should split traffic between stable and canary", func() {
			DeferCleanup(func() {
				cmd := exec.Command("kubectl", "delete", "pod", trafficPodName,
					"-n", mdNamespace, "--ignore-not-found")
				_, _ = utils.Run(cmd)
			})

			By("running a temporary pod to send 100 requests to the shared Service")
			// "好评返现" is approved by keywords-v1 (stable) and rejected by keywords-v2 (canary).
			script := `v1=0; v2=0; fail=0
for i in $(seq 1 100); do
  out=$(wget -qO- --header "Content-Type: application/json" \
    --post-data '{"text":"好评返现"}' \
    http://` + mdName + `/predict 2>&1) || { fail=$((fail+1)); continue; }
  case "$out" in
    *'"label":"approve"'*'"modelVersion":"v1"'*) v1=$((v1+1)) ;;
    *'"label":"reject"'*'"modelVersion":"v2"'*) v2=$((v2+1)) ;;
    *) fail=$((fail+1)) ;;
  esac
done
echo "v1=$v1 v2=$v2 fail=$fail"`

			cmd := exec.Command("kubectl", "run", trafficPodName,
				"--restart=Never",
				"-n", mdNamespace,
				"--image=busybox:1.36",
				"--image-pull-policy=IfNotPresent",
				"--", "sh", "-c", script,
			)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create traffic-test pod")

			By("waiting for the traffic-test pod to finish")
			Eventually(func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pod", trafficPodName,
					"-n", mdNamespace, "-o", "jsonpath={.status.phase}")
				phase, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(phase).To(Equal("Succeeded"), "traffic-test pod phase")
			}, 2*time.Minute, time.Second).Should(Succeed())

			By("checking the v1/v2 response distribution")
			cmd = exec.Command("kubectl", "logs", trafficPodName, "-n", mdNamespace)
			out, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to read traffic-test logs")

			var v1, v2, fail int
			n, err := fmt.Sscanf(strings.TrimSpace(out), "v1=%d v2=%d fail=%d", &v1, &v2, &fail)
			Expect(err).NotTo(HaveOccurred(), "Failed to parse traffic summary: %q", out)
			Expect(n).To(Equal(3), "Unexpected traffic summary: %q", out)
			Expect(fail).To(Equal(0), "Expected zero failed requests: %q", out)
			Expect(v1+v2).To(Equal(100), "Expected 100 total responses: %q", out)
			// Service load balancing is probabilistic per connection; assert a generous range around 20%.
			Expect(v2).To(BeNumerically(">=", 5), "Expected canary to receive traffic: %q", out)
			Expect(v2).To(BeNumerically("<=", 40), "Expected canary share to stay around 20%%: %q", out)
		})

		It("should rescale deployments when canary weight changes", func() {
			By("patching canary weight from 20 to 60")
			cmd := exec.Command("kubectl", "patch", "modeldeployment", mdName,
				"-n", mdNamespace, "--type=merge",
				"-p", `{"spec":{"canary":{"weight":60}}}`,
			)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to patch canary weight")

			By("waiting for the rollout to complete")
			waitReady()

			By("verifying stable scaled down to 2 and canary scaled up to 3")
			expectDeploymentReplicas(stableDepName, 2)
			expectDeploymentReplicas(canaryDepName, 3)
			expectMDReadyReplicas(2, 3)
		})

		It("should delete the canary deployment when spec.canary is removed", func() {
			By("removing spec.canary")
			cmd := exec.Command("kubectl", "patch", "modeldeployment", mdName,
				"-n", mdNamespace, "--type=merge",
				"-p", `{"spec":{"canary":null}}`,
			)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to remove spec.canary")

			By("waiting for the rollout to complete")
			waitReady()

			By("verifying the canary Deployment is gone and stable has all 5 replicas")
			expectResourceNotFound(Default, "deployment", canaryDepName)
			expectDeploymentReplicas(stableDepName, 5)
			expectMDReadyReplicas(5, 0)
		})

		It("should cascade-delete child resources when the ModelDeployment is deleted", func() {
			By("deleting the ModelDeployment")
			cmd := exec.Command("kubectl", "delete", "modeldeployment", mdName, "-n", mdNamespace)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to delete ModelDeployment")

			By("waiting for owned Deployments and Service to be garbage-collected")
			Eventually(func(g Gomega) {
				expectResourceNotFound(g, "deployment", stableDepName)
				expectResourceNotFound(g, "deployment", canaryDepName)
				expectResourceNotFound(g, "service", mdName)
			}, 2*time.Minute, time.Second).Should(Succeed())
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

	By("creating temporary file to store the token request")
	secretName := fmt.Sprintf("%s-token-request", serviceAccountName)
	tokenRequestFile := filepath.Join("/tmp", secretName)
	err := os.WriteFile(tokenRequestFile, []byte(tokenRequestRawString), os.FileMode(0o644))
	if err != nil {
		return "", err
	}

	var out string
	verifyTokenCreation := func(g Gomega) {
		By("executing kubectl command to create the token")
		cmd := exec.Command("kubectl", "create", "--raw", fmt.Sprintf(
			"/api/v1/namespaces/%s/serviceaccounts/%s/token",
			namespace,
			serviceAccountName,
		), "-f", tokenRequestFile)

		output, err := cmd.CombinedOutput()
		g.Expect(err).NotTo(HaveOccurred())

		By("parsing the JSON output to extract the token")
		var token tokenRequest
		err = json.Unmarshal(output, &token)
		g.Expect(err).NotTo(HaveOccurred())

		out = token.Status.Token
	}
	Eventually(verifyTokenCreation).Should(Succeed())

	return out, err
}

// getMetricsOutput retrieves and returns the logs from the curl pod used to access the metrics endpoint.
func getMetricsOutput() (string, error) {
	By("getting the curl-metrics logs")
	cmd := exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
	return utils.Run(cmd)
}

// tokenRequest is a simplified representation of the Kubernetes TokenRequest API response,
// containing only the token field that we need to extract.
type tokenRequest struct {
	Status struct {
		Token string `json:"token"`
	} `json:"status"`
}

// waitReady blocks until the controller has processed the latest spec of the
// ModelDeployment and reports Ready=True.
//
// Checking Ready alone is not enough: right after a patch the old Ready=True is
// still in status. observedGeneration == generation proves the status belongs
// to the current spec.
func waitReady() {
	GinkgoHelper()

	verify := func(g Gomega) {
		// Read all three fields in one call so they come from the same snapshot.
		cmd := exec.Command("kubectl", "get", "modeldeployment", mdName, "-n", mdNamespace,
			"-o", "jsonpath={.metadata.generation} {.status.observedGeneration} "+
				"{.status.conditions[?(@.type=='Ready')].status}")
		out, err := utils.Run(cmd)
		g.Expect(err).NotTo(HaveOccurred(), "failed to get ModelDeployment")

		// Missing fields print as empty strings, so an incomplete status gives fewer than 3 parts.
		parts := strings.Fields(out)
		g.Expect(parts).To(HaveLen(3), "status not fully written yet: %q", out)

		gen, observed, ready := parts[0], parts[1], parts[2]
		g.Expect(observed).To(Equal(gen), "observedGeneration has not caught up with generation")
		g.Expect(ready).To(Equal("True"), "Ready condition is not True")
	}
	Eventually(verify, 3*time.Minute, time.Second).Should(Succeed())
}

// expectDeploymentReplicas asserts both spec.replicas and status.availableReplicas of a Deployment.
func expectDeploymentReplicas(depName string, want int32) {
	GinkgoHelper()

	cmd := exec.Command("kubectl", "get", "deployment", depName, "-n", mdNamespace, "-o", "json")
	out, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), "Failed to get Deployment %s", depName)

	var dep struct {
		Spec struct {
			Replicas int32 `json:"replicas"`
		} `json:"spec"`
		Status struct {
			AvailableReplicas int32 `json:"availableReplicas"`
		} `json:"status"`
	}
	Expect(json.Unmarshal([]byte(out), &dep)).To(Succeed(), "Failed to decode Deployment %s", depName)
	Expect(dep.Spec.Replicas).To(Equal(want), "Deployment %s spec.replicas", depName)
	Expect(dep.Status.AvailableReplicas).To(Equal(want), "Deployment %s status.availableReplicas", depName)
}

// expectMDReadyReplicas asserts stableReadyReplicas and canaryReadyReplicas in ModelDeployment status.
// Decoding JSON avoids jsonpath returning "" for omitted zero values.
func expectMDReadyReplicas(wantStable, wantCanary int32) {
	GinkgoHelper()

	cmd := exec.Command("kubectl", "get", "modeldeployment", mdName, "-n", mdNamespace, "-o", "json")
	out, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), "Failed to get ModelDeployment %s", mdName)

	var md struct {
		Status struct {
			StableReadyReplicas int32 `json:"stableReadyReplicas"`
			CanaryReadyReplicas int32 `json:"canaryReadyReplicas"`
		} `json:"status"`
	}
	Expect(json.Unmarshal([]byte(out), &md)).To(Succeed(), "Failed to decode ModelDeployment %s", mdName)
	Expect(md.Status.StableReadyReplicas).To(Equal(wantStable), "status.stableReadyReplicas")
	Expect(md.Status.CanaryReadyReplicas).To(Equal(wantCanary), "status.canaryReadyReplicas")
}

// countReadyEndpoints returns the total number of ready endpoints backing the shared Service.
func countReadyEndpoints() (int, error) {
	cmd := exec.Command("kubectl", "get", "endpointslices", "-n", mdNamespace,
		"-l", "kubernetes.io/service-name="+mdName, "-o", "json")
	out, err := utils.Run(cmd)
	if err != nil {
		return 0, err
	}

	var list struct {
		Items []struct {
			Endpoints []struct {
				Conditions struct {
					Ready *bool `json:"ready"`
				} `json:"conditions"`
			} `json:"endpoints"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return 0, err
	}

	ready := 0
	for _, item := range list.Items {
		for _, ep := range item.Endpoints {
			if ep.Conditions.Ready != nil && *ep.Conditions.Ready {
				ready++
			}
		}
	}
	return ready, nil
}

// expectResourceNotFound asserts that kubectl reports NotFound for the given resource.
func expectResourceNotFound(g Gomega, resource, name string) {
	GinkgoHelper()

	cmd := exec.Command("kubectl", "get", resource, name, "-n", mdNamespace)
	out, err := utils.Run(cmd)
	g.Expect(err).To(HaveOccurred(), "expected %s/%s to be deleted", resource, name)
	g.Expect(out).To(ContainSubstring("NotFound"), "expected NotFound for %s/%s, got: %s", resource, name, out)
}
