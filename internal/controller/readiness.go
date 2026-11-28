package controller

import (
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	servingv1alpha1 "github.com/zhexizx/modelserve-operator/api/v1alpha1"
)

type observation struct {
	stableReady int32
	canaryReady int32
	stableDone  bool
	canaryDone  bool
}

// deploymentReady reports whether dep has finished rolling out to its latest
// generation with exactly want non-terminating, updated, and available replicas.
// Checking ReadyReplicas alone would false-positive during a rolling update
// while old Pods are still ready (same criteria as `kubectl rollout status`).
func deploymentReady(dep *appsv1.Deployment, want int32) bool {
	status := dep.Status
	complete := status.ObservedGeneration >= dep.Generation &&
		status.UpdatedReplicas == want && status.AvailableReplicas == want && status.Replicas == want

	return complete
}

func setStatusConditions(md *servingv1alpha1.ModelDeployment, obs observation, reconcileErr error) {
	switch {
	case reconcileErr != nil:
		setCond(md, servingv1alpha1.ConditionDegraded, metav1.ConditionTrue, servingv1alpha1.ReasonReconcileError, reconcileErr.Error())
		setCond(md, servingv1alpha1.ConditionReady, metav1.ConditionFalse, servingv1alpha1.ReasonReconcileError, "")
		setCond(md, servingv1alpha1.ConditionProgressing, metav1.ConditionFalse, servingv1alpha1.ReasonReconcileError, "")
	case obs.canaryDone && obs.stableDone:
		setCond(md, servingv1alpha1.ConditionDegraded, metav1.ConditionFalse, servingv1alpha1.ReasonReconcileSuccess, "")
		setCond(md, servingv1alpha1.ConditionReady, metav1.ConditionTrue, servingv1alpha1.ReasonAllReplicasReady, "")
		setCond(md, servingv1alpha1.ConditionProgressing, metav1.ConditionFalse, servingv1alpha1.ReasonRolloutComplete, "")
	default:
		setCond(md, servingv1alpha1.ConditionDegraded, metav1.ConditionFalse, servingv1alpha1.ReasonReconcileSuccess, "")
		setCond(md, servingv1alpha1.ConditionReady, metav1.ConditionFalse, servingv1alpha1.ReasonReplicasNotReady, "")
		setCond(md, servingv1alpha1.ConditionProgressing, metav1.ConditionTrue, servingv1alpha1.ReasonRollingOut, "")
	}
}

func setCond(md *servingv1alpha1.ModelDeployment, condType string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&md.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: md.Generation,
	})
}

// applyStatus updates md.Status in memory from the reconcile outcome:
//   - ObservedGeneration is always advanced to md.Generation to indicate this
//     revision was processed (success or failure is reflected in Degraded).
//   - Stable/Canary ready counts are only overwritten on success so a partial
//     observation on error does not flash 0/0.
func applyStatus(md *servingv1alpha1.ModelDeployment, obs observation, reconcileErr error) {
	md.Status.ObservedGeneration = md.Generation
	if reconcileErr == nil {
		md.Status.StableReadyReplicas = obs.stableReady
		md.Status.CanaryReadyReplicas = obs.canaryReady
	}
	setStatusConditions(md, obs, reconcileErr)
}
