-------------------------- MODULE MCrequest_run ---------------------------
(***************************************************************************)
(* What the model checker needs on top of the specification: a            *)
(* configuration file cannot write a sequence.                            *)
(***************************************************************************)
EXTENDS request_run, FiniteSets

\* Two control planes: the gate of one reads the other, and each is
\* cordoned, drained and rebooted as a worker is. A worker adds no rule of
\* its own and made the state space too large to finish (176 million
\* states in 47 minutes, 36 million distinct and the queue still growing).
MCOrder == <<"c1", "c2">>
MCCPs == {"c1", "c2"}

\* At most two reports in flight: an agent that would send a third waits
\* until one is delivered. Late and reordered delivery stay (LateReports);
\* an unbounded queue made the state space too large to finish.
NetBound == Cardinality(net) <= 2
=============================================================================
