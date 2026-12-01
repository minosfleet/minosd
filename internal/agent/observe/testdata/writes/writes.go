// Package writes is what the observe package must never look like: it is
// read by the no-write test, to show that the test sees each of these calls.
// Nothing builds or runs it.
package writes

import (
	"context"
	"net/http"
	"os"

	"github.com/cosi-project/runtime/pkg/resource"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

func talos(ctx context.Context, c *client.Client) {
	_ = c.Reboot(ctx)
	_, _ = c.ApplyConfiguration(ctx, &machineapi.ApplyConfigurationRequest{})
	_ = c.COSI.Destroy(ctx, resource.NewMetadata("ns", "type", "id", resource.VersionUndefined))
	later := c.Upgrade // a method taken as a value
	_ = later
}

func kube(ctx context.Context, cs *kubernetes.Clientset) {
	_ = cs.CoreV1().Secrets("default").Delete(ctx, "x", metav1.DeleteOptions{})
}

func raw(c *http.Client) {
	_, _ = c.Post("https://example.invalid", "text/plain", nil)
}

func files(f *os.File) {
	_, _ = f.Write(nil)
	_ = os.Remove("x")
}
