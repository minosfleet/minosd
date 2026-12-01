package kube

import (
	"context"
	"errors"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ErrNotDecided: whether the agent's Deployment is going could not be read.
// Its text names the class of the failure, never the API server's message.
var ErrNotDecided = errors.New("kube: whether the agent's Deployment is being deleted could not be read")

// Going reads the agent's own Deployment once, by its name, and reports
// whether it is going for good: it is not there, or it is being deleted.
// It is asked only when the process is told to end, to tell a detach (or a
// delete by hand) from a restart, a rollout or a drain, which leave the
// Deployment as it was.
//
// Only those two answers count. Anything else is an error, and the caller
// says no goodbye: Forbidden (the Role does not allow the read, as for an
// agent attached by an older minosctl, or the Role is gone already), a
// failure, a timeout, and an answer that is not this Deployment.
func Going(ctx context.Context, c Deployments) (bool, error) {
	d, err := c.Get(ctx, Deployment, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		// NotFound alone, with the details of this very object: a 404 of
		// another kind (a path the API server does not serve) is not the
		// Deployment's answer.
		var status apierrors.APIStatus
		if errors.As(err, &status) {
			if det := status.Status().Details; det != nil && det.Name == Deployment && det.Group == "apps" && det.Kind == "deployments" {
				return true, nil
			}
		}
		return false, errors.Join(ErrNotDecided, errors.New(reason(err)))
	case err != nil:
		return false, errors.Join(ErrNotDecided, errors.New(reason(err)))
	case d == nil || d.Name != Deployment || d.Namespace != Namespace:
		return false, errors.Join(ErrNotDecided, errors.New("the answer is not the agent's Deployment"))
	}
	return d.DeletionTimestamp != nil, nil
}
