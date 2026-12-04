\* SPDX-FileCopyrightText: 2026 Afterfault
\* SPDX-License-Identifier: AGPL-3.0-only

---------------------------- MODULE MandateBudget ----------------------------
(***************************************************************************)
(* Mandate budget accounting (docs/mandates.md): held payments approved   *)
(* by one mandate, under concurrency.                                      *)
(*                                                                         *)
(* Each request r in Reqs is a held payment of Amount[r]. Every request   *)
(* has the approvers in Workers working on it at once: the control plane's *)
(* approval of a newly stored report, run again by a replayed report, a    *)
(* second replica or a retry. A worker charges the mandate, then sends the *)
(* approval to the agent; the agent takes the first decision only, so a    *)
(* person may approve or reject the request first, and then the worker     *)
(* refunds the charge. A decision may also be lost on the way (the         *)
(* agent's answer never comes back): the charge stays, as in the code,     *)
(* since the payment may have been made.                                   *)
(*                                                                         *)
(* With Atomic, the charge is the store's one conditional UPDATE (spend,   *)
(* count and per-payment cap checked and charged in one step); without it *)
(* the check and the charge are separate steps (read, then write), as a    *)
(* naive check-then-charge would be. With Idempotent, a request is charged *)
(* at most once (the charge row's primary key on session and action).      *)
(*                                                                         *)
(* Not modelled: the window, origin and currency checks (pure functions   *)
(* of the mandate and the request, checked in Go tests) and revocation     *)
(* (a column the same UPDATE reads).                                       *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS Reqs, Workers, Amount, Budget, Per, MaxCount, Atomic, Idempotent

VARIABLES
    spent,    \* the mandate's spent amount, as stored
    uses,     \* the mandate's use count, as stored
    charges,  \* charges[r]: charge rows of request r
    status,   \* the agent's record of r: pending, then its one decision
    paid,     \* requests the agent released on a mandate's approval
    pc,       \* each worker's step
    seen      \* what a non-atomic worker read: <<spent, uses>>

vars == <<spent, uses, charges, status, paid, pc, seen>>

W == Reqs \X Workers

RECURSIVE SumOf(_)
SumOf(S) == IF S = {} THEN 0 ELSE LET x == CHOOSE x \in S : TRUE IN Amount[x] + SumOf(S \ {x})

RECURSIVE Ledger(_)
Ledger(S) == IF S = {} THEN 0 ELSE LET x == CHOOSE x \in S : TRUE IN charges[x] * Amount[x] + Ledger(S \ {x})

Init ==
    /\ spent = 0
    /\ uses = 0
    /\ charges = [r \in Reqs |-> 0]
    /\ status = [r \in Reqs |-> "pending"]
    /\ paid = {}
    /\ pc = [w \in W |-> "start"]
    /\ seen = [w \in W |-> <<0, 0>>]

Goto(w, s) == pc' = [pc EXCEPT ![w] = s]

\* The worker reads the stored record: only a pending payment within the
\* per-payment cap goes on.
Begin(w) ==
    /\ pc[w] = "start"
    /\ IF status[w[1]] = "pending" /\ Amount[w[1]] <= Per THEN Goto(w, "charge") ELSE Goto(w, "done")
    /\ UNCHANGED <<spent, uses, charges, status, paid, seen>>

CanCharge(r, s, u) ==
    /\ s + Amount[r] <= Budget
    /\ u < MaxCount
    /\ Idempotent => charges[r] = 0

Charged(r, s, u) ==
    /\ spent' = s + Amount[r]
    /\ uses' = u + 1
    /\ charges' = [charges EXCEPT ![r] = @ + 1]

\* The store's conditional UPDATE: check and charge in one step. A
\* refused charge, or one already made, ends the worker.
ChargeAtomic(w) ==
    /\ Atomic
    /\ pc[w] = "charge"
    /\ IF CanCharge(w[1], spent, uses)
       THEN Charged(w[1], spent, uses) /\ Goto(w, "decide")
       ELSE UNCHANGED <<spent, uses, charges>> /\ Goto(w, "done")
    /\ UNCHANGED <<status, paid, seen>>

ChargeRead(w) ==
    /\ ~Atomic
    /\ pc[w] = "charge"
    /\ seen' = [seen EXCEPT ![w] = <<spent, uses>>]
    /\ Goto(w, "write")
    /\ UNCHANGED <<spent, uses, charges, status, paid>>

ChargeWrite(w) ==
    /\ ~Atomic
    /\ pc[w] = "write"
    /\ IF CanCharge(w[1], seen[w][1], seen[w][2])
       THEN Charged(w[1], seen[w][1], seen[w][2]) /\ Goto(w, "decide")
       ELSE UNCHANGED <<spent, uses, charges>> /\ Goto(w, "done")
    /\ UNCHANGED <<status, paid, seen>>

Refund(r) ==
    /\ spent' = spent - Amount[r]
    /\ uses' = uses - 1
    /\ charges' = [charges EXCEPT ![r] = @ - 1]

\* The approval reaches the agent: it releases a pending request and pays,
\* or refuses (decided already) and the worker refunds its charge.
Decide(w) ==
    /\ pc[w] = "decide"
    /\ LET r == w[1] IN
       IF status[r] = "pending"
       THEN /\ status' = [status EXCEPT ![r] = "mandate"]
            /\ paid' = paid \cup {r}
            /\ UNCHANGED <<spent, uses, charges>>
       ELSE /\ Refund(r)
            /\ UNCHANGED <<status, paid>>
    /\ Goto(w, "done")
    /\ UNCHANGED seen

\* The approval's fate is unknown: the charge stays.
DecideLost(w) ==
    /\ pc[w] = "decide"
    /\ Goto(w, "done")
    /\ UNCHANGED <<spent, uses, charges, status, paid, seen>>

\* A person decides first.
Person(r) ==
    /\ status[r] = "pending"
    /\ \E d \in {"approved", "rejected"} : status' = [status EXCEPT ![r] = d]
    /\ UNCHANGED <<spent, uses, charges, paid, pc, seen>>

Next ==
    \/ \E w \in W : Begin(w) \/ ChargeAtomic(w) \/ ChargeRead(w) \/ ChargeWrite(w) \/ Decide(w) \/ DecideLost(w)
    \/ \E r \in Reqs : Person(r)

Spec == Init /\ [][Next]_vars

TypeOK ==
    /\ spent \in Nat /\ uses \in Nat
    /\ charges \in [Reqs -> Nat]
    /\ status \in [Reqs -> {"pending", "mandate", "approved", "rejected"}]
    /\ paid \subseteq Reqs

\* What the mandate paid never goes over its budget or its count.
NoOverspend == SumOf(paid) <= Budget /\ Cardinality(paid) <= MaxCount

\* No payment above the per-payment cap.
WithinPer == \A r \in paid : Amount[r] <= Per

RECURSIVE Count(_)
Count(S) == IF S = {} THEN 0 ELSE LET x == CHOOSE x \in S : TRUE IN charges[x] + Count(S \ {x})

\* The stored spend and count are the charges made, and within bounds.
LedgerTrue ==
    /\ spent = Ledger(Reqs)
    /\ uses = Count(Reqs)
    /\ spent <= Budget /\ uses <= MaxCount

\* A request is charged at most once, and a paid one is charged.
OneChargePerAction ==
    /\ \A r \in Reqs : charges[r] <= 1
    /\ \A r \in paid : charges[r] = 1

\* Only a mandate's approval pays.
PaidByMandate == \A r \in paid : status[r] = "mandate"

DefaultAmount == [r \in Reqs |-> CASE r = "a" -> 60 [] r = "b" -> 50 [] OTHER -> 55]
=============================================================================
