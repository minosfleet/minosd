// Package sneaks is what the observe package must never look like either:
// writes that are not calls of a watched function. Each goes through an
// interface, a type assertion or reflection, so that the method called
// belongs to no watched package. It is read by the no-write test, to show
// that the test sees each of them. Nothing builds or runs it.
package sneaks

import (
	"context"
	"io"
	"net/smtp"
	"reflect"

	"github.com/siderolabs/talos/pkg/machinery/client"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

// A named interface of this module that a Talos client fits.
type restarter interface {
	Reboot(ctx context.Context, opts ...client.RebootMode) error
}

func named(ctx context.Context, c *client.Client) error {
	var r restarter = c
	return r.Reboot(ctx)
}

// An interface without a name.
func anonymous(ctx context.Context, c *client.Client) error {
	var r interface {
		Reset(ctx context.Context, graceful, reboot bool) error
	} = c
	return r.Reset(ctx, true, true)
}

// A type assertion on a client that was handed over as something smaller.
func asserted(ctx context.Context, secrets any) error {
	if d, ok := secrets.(interface {
		Delete(context.Context, string, metav1.DeleteOptions) error
	}); ok {
		return d.Delete(ctx, "x", metav1.DeleteOptions{})
	}
	switch s := secrets.(type) {
	case corev1client.SecretInterface:
		return s.DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{})
	}
	return nil
}

// An interface of a package nobody looked at, and a method found by name.
func borrowed(c *client.Client, w io.WriteCloser) {
	_ = w.Close()
	reflect.ValueOf(c).MethodByName("Reboot").Call(nil)
}

// A package that reaches out and is not on the list of imports: no call of
// it is on any list, because nobody watched for it.
var _ = smtp.SendMail
