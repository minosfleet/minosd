# 0036. Detach acts on the record in the cluster only where the owner's own copy agrees

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0030](0030-attach-records-what-the-feature-was.md) made `minosctl
attach --apply` record, in a ConfigMap in `minosd-system`, what "Talos API
access from Kubernetes" was on every control plane machine, and made
`minosctl detach` put every machine back to that. The ADR stated the
price: whoever may update ConfigMaps in that namespace can change the
record.

A review reproduced what that buys on a test cluster:

- A record edited to say that a switched-off field with access lists was
  there before attach: detach wrote those lists into the machine
  configuration, which never held them, and reported success.
- A record edited to say that attach wrote nothing: detach sent no patch,
  removed the record and the namespace, printed "Detached" and exited with
  0, with the feature still on in attach's form.
- By the same reasoning, a record edited to say that attach wrote the
  document makes detach delete a document that is the owner's own, where
  the owner held the feature in exactly attach's form.

Nothing in the cluster tells an edited record from a real one. Attach has
always written a copy of the record to the owner's machine,
`attach-record.yaml`, next to the material.

Weighed and refused: signing the record (a key to keep, for something the
owner already holds as a file), and a second label only attach writes (one
more thing to forge).

## Decision

- `minosctl detach` takes the owner's copy with `--record-file`, once for
  every file. The files are put together machine by machine; two that say
  different things of one machine are refused before the cluster is read.
- `attach --apply` writes into its file only the machines on which it did
  not find attach's form already. A machine that already holds exactly
  what attach writes is never written into the file, whatever the
  cluster's record says of it and whether there is a record: this run did
  not switch it on and cannot say who did. Nothing the cluster says enters
  an owner's file, and no file says "attach wrote nothing" of a machine in
  attach's form. Attach names such machines, and writes no file when none
  is left.
- Where a file names a machine and the cluster's record does not, while
  the machine holds attach's form or cannot be read, the machine is left,
  the namespace and the record stay, and detach exits with 1.
- For each control plane machine, detach acts on what the record in the
  cluster says only where the file says the same of that machine: the form
  before attach, and what attach wrote. The machine's address and Talos
  version are not compared.
- Where no file is given, the file does not name the machine, or the two
  differ:
  - detach does not change the machine's configuration, whatever the
    record says was there before, with or without lists;
  - it does not accept "attach wrote nothing here" for a machine that
    holds exactly attach's form, or that could not be read;
  - it says why, prints the patch that removes attach's form, keeps the
    record and the namespace, and exits with 1.
- What needs no file: removing attach's Kubernetes objects; a machine that
  is as the record says it was; a machine that holds a form attach does
  not write.
- A file that is given and cannot be used stops detach before it reads the
  cluster. The message names the path and nothing the file holds.
- The patch detach prints for such a machine is the one that removes
  attach's form. Lists that only the record in the cluster names are shown
  as that record's word and are not put into a patch.

## Consequences

- Given every file attach wrote, an edited record makes detach stop with
  exit code 1 and leave a machine to the owner.
- The owner has to keep every `attach-record.yaml`. Without them the Talos
  side of detach is by hand. Detach prints one text with the two delete
  patches, for the field and for the document, not a patch per machine;
  the owner applies the right one to each machine and runs detach again,
  which needs no file once the machines are back.
- Without the file, a field of the owner's own from before attach
  (`enabled: false`, lists) is not restored by anything detach prints. It
  is shown as text, as the cluster's record says it, and the owner writes
  it back by hand.
- Every ordinary detach now needs the flag, also where the record says
  that nothing was there before attach: such a record and one edited to
  delete the owner's own document are the same record.
- One cluster can have several record files, and a later one does not
  replace an earlier one.
- `attach --apply` over an attach by hand, and an owner who holds the
  feature in exactly attach's form, no longer get a clean detach while the
  machine holds that form: detach leaves it, prints the patches and exits
  with 1. Before, such a run ended with 0 and the feature on.
- Two files that differ about a machine are refused whatever the reason;
  the owner looks at both and gives the one that is right about it.
- The file is tied to a cluster by the names of its control plane machines
  only.

Later (2026-11-24): the agent's Role also lets it read its own Deployment, by name, so that it can say goodbye to the hub while detach deletes the Deployment first. See [ADR-0047](0047-agent-goodbye.md).

Later (2026-11-25): attach writes into a new directory per run under `~/.local/state/minosd/attach/CLUSTER-ID/` unless `--out` names one, and `minosctl detach --cluster-id` takes every record file there as if each were given with `--record-file`. See [ADR-0062](0062-attach-token-by-value-and-a-directory-per-run.md).
