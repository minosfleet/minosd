# Attaching the cluster c-7f3a9d2e to https://hub.example:8443

Written by `minosctl attach` for Talos 1.13. Nothing has been applied
by writing these files. Read them before you apply them: they give a pod in
your cluster the Talos role `os:admin`.

| File | What it is |
|---|---|
| `talos-attach-patch.yaml` | the one change of the Talos configuration, for every control plane machine |
| `namespace.yaml` | the namespace `minosd-system` |
| `agent.yaml` | the agent and what it needs, in `minosd-system`; one Role with its RoleBinding in `kube-system` that lets the agent list the Deployments and DaemonSets there (`minosd-agent-components`); and one ClusterRole with its ClusterRoleBinding, of no namespace, that lets it list Nodes (`minosd-agent-nodes`) |
| `talos-detach-patch.yaml` | removes the change of `talos-attach-patch.yaml` again |

The join token is not in these files. It stays in your file
`/path/to/join-token`
until step 3 reads it.

## Attach

`minosctl attach --apply` with the same arguments does these steps for you,
with your `--kubeconfig`, `--kube-context` and `--talosconfig`. Before it
changes a machine it also records, in the cluster and in a file
`attach-record.yaml` here, in which form each control plane machine held
"Talos API access from Kubernetes" before; `minosctl detach --record-file
attach-record.yaml` puts every machine back to exactly that. Keep every
such file attach writes for this cluster, and give them all to detach: the
record in the cluster can be edited in the cluster, and detach changes a
machine only where your files say the same.

By hand nothing is recorded: `minosctl detach` then removes the objects and
leaves the Talos configuration to you (step 2 of "Detach" below). Look at
the machine configuration first. If it already holds the field
`machine.features.kubernetesTalosAPIAccess`, in any form, also switched
off, the patch of step 1 is not what you want. Talos merges the patch into
the field: this role and namespace are added to the lists that are there,
and all of it is switched on. Remove the field first, or let `minosctl attach
--apply` do it: it replaces a switched-off field and puts it back on detach.

With your own files and addresses in place of the `<...>`:

1. Switch the feature on, on every control plane machine. No reboot.

   ```sh
   talosctl --talosconfig <talosconfig> -n <control plane address> \
     patch machineconfig --patch @talos-attach-patch.yaml --mode=no-reboot
   ```

   Talos then creates what the feature needs. Wait until this answers:

   ```sh
   kubectl --kubeconfig <kubeconfig> --context <context> \
     wait --for=condition=Established --timeout=120s crd/serviceaccounts.talos.dev
   ```

2. Create the namespace.

   ```sh
   kubectl --kubeconfig <kubeconfig> --context <context> \
     apply --server-side --field-manager=minosctl -f namespace.yaml
   ```

3. Put the join token into the cluster, straight from its file.

   ```sh
   kubectl --kubeconfig <kubeconfig> --context <context> \
     create secret generic minosd-agent-join-token --namespace minosd-system \
     --from-file=token='/path/to/join-token'
   kubectl --kubeconfig <kubeconfig> --context <context> \
     label secret minosd-agent-join-token --namespace minosd-system \
     app.kubernetes.io/part-of=minosd app.kubernetes.io/managed-by=minosctl
   ```

4. Start the agent.

   ```sh
   kubectl --kubeconfig <kubeconfig> --context <context> \
     apply --server-side --field-manager=minosctl -f agent.yaml
   ```

## Detach

`minosctl detach --dry-run` lists what would be removed and what stays;
`minosctl detach` removes it. Neither needs the hub. After `minosctl attach
--apply`, detach also puts the Talos configuration back as it was, when it
is given every `attach-record.yaml` that attach wrote for this cluster, each
with `--record-file`. After an
attach by hand it does not touch the Talos configuration, and says so: it
cannot know that the feature was off before. By hand:

1. Delete the agent's Deployment first, then the namespace with everything
   attach put into it. With the Deployment going while its Role is still
   there, the agent says goodbye to the hub; a namespace deleted alone can
   take the Role first, and the hub is not told. Look first: if you put
   anything of your own into `minosd-system`, it goes too.

   ```sh
   kubectl --kubeconfig <kubeconfig> --context <context> \
     --namespace minosd-system delete deployment minosd-agent --wait
   kubectl --kubeconfig <kubeconfig> --context <context> \
     delete namespace minosd-system
   ```

   If the namespace does not go, an object in the namespace is held by a finalizer
   (a name in its `metadata.finalizers`). Do not wait: do step 2 now, in
   another terminal. Then run `minosctl detach`, which removes such a
   finalizer from the objects attach created and says what else is held; or
   see "Detach by hand" in the documentation of attach.

   Then delete the agent's Role and RoleBinding in `kube-system` and its
   ClusterRole and ClusterRoleBinding `minosd-agent-nodes`, and the manage
   mode's Role and RoleBinding in `kube-system` and its ClusterRole and
   ClusterRoleBinding, by their names: they are not in the namespace and do
   not go with it (the last two commands pass on a cluster that was never
   in the manage mode).

   ```sh
   kubectl --kubeconfig <kubeconfig> --context <context> --namespace kube-system \
     delete rolebindings.v1.rbac.authorization.k8s.io,roles.v1.rbac.authorization.k8s.io minosd-agent-components
   kubectl --kubeconfig <kubeconfig> --context <context> \
     delete clusterrolebindings.v1.rbac.authorization.k8s.io,clusterroles.v1.rbac.authorization.k8s.io minosd-agent-nodes --ignore-not-found
   kubectl --kubeconfig <kubeconfig> --context <context> --namespace kube-system \
     delete rolebinding,role -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
   kubectl --kubeconfig <kubeconfig> --context <context> \
     delete clusterrolebinding,clusterrole -l app.kubernetes.io/managed-by=minosctl --field-selector metadata.name=minosd-agent-manage
   ```

2. Switch the feature off, on every control plane machine. No reboot. Skip
   this step if the feature was on before you attached, or if anything else
   in the cluster uses "Talos API access from Kubernetes".

   ```sh
   talosctl --talosconfig <talosconfig> -n <control plane address> \
     patch machineconfig --patch @talos-detach-patch.yaml --mode=no-reboot
   ```

   An upgrade to Talos 1.14 keeps the change in this form: the same patch
   removes it there. Use a `talosctl` of the line the machine is on then.

What stays after detach, because Talos creates it when the feature is
switched on and has no way to remove it: the CustomResourceDefinition
`serviceaccounts.talos.dev` with its APIService `v1alpha1.talos.dev`, the
Service `default/talos` with its EndpointSlices and its IPAddress, and one
key in the ConfigMap `kube-system/talos-bootstrap-manifests-inventory`.
Nothing uses them once the feature is off. Do not delete the
CustomResourceDefinition by hand: Talos creates it once and never again, and
without it the feature cannot be switched on a second time. The stored configuration file of
each control plane machine was rewritten by the patch: its comments are
gone. A copy of the agent's Talos certificate can make longer-lived
admin credentials until it expires, at most six hours after detach: if one
was ever taken, rotate the Talos and Kubernetes CAs.
