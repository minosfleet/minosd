-------------------------- MODULE MClink_protocol --------------------------
(***************************************************************************)
(* What the model checker needs on top of the specification.               *)
(***************************************************************************)
EXTENDS link_protocol

\* A configuration file cannot write a negative number.
Unlimited == NoLimit
=============================================================================
