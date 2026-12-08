-------------------------- MODULE MCrequest_run ---------------------------
(***************************************************************************)
(* What the model checker needs on top of the specification: a            *)
(* configuration file cannot write a sequence.                            *)
(***************************************************************************)
EXTENDS request_run

\* Two control planes (the gate of one reads the other) and a worker: the
\* smallest cluster in which every rule has a machine to act on.
MCOrder == <<"c1", "c2", "w1">>
MCCPs == {"c1", "c2"}
=============================================================================
