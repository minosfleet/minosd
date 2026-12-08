-------------------------- MODULE MCrequest_run ---------------------------
(***************************************************************************)
(* What the model checker needs on top of the specification: a            *)
(* configuration file cannot write a sequence.                            *)
(***************************************************************************)
EXTENDS request_run

\* Three control planes, so that one may be down and etcd keep quorum, and
\* one worker.
MCOrder == <<"c1", "c2", "c3", "w1">>
MCCPs == {"c1", "c2", "c3"}
=============================================================================
