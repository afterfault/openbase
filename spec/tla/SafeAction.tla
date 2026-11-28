\* SPDX-FileCopyrightText: 2026 Afterfault
\* SPDX-License-Identifier: AGPL-3.0-only

----------------------------- MODULE SafeAction -----------------------------
(***************************************************************************)
(* The hold, approve, reject and timeout protocol of safe-action mode      *)
(* (docs/safe-actions.md), across the agent, the control plane, the        *)
(* report path, the leader sweep and checkpoint forks.                     *)
(*                                                                         *)
(* One session S runs one sandbox, the "src" copy of the agent. A          *)
(* checkpoint snapshots that sandbox; a fork F restores it as the "fork"   *)
(* copy, which answers to S's identity until its rebind. The page issues   *)
(* the requests in Req once, in S. A request is "held" (paused at the      *)
(* target-session Fetch stage), "browser" (continued there and waiting at  *)
(* the browser-session backstop for its ticket), "sent" or "failed".       *)
(*                                                                         *)
(* An action id is <<request, re-hold, book generation, copy>>: a re-hold  *)
(* (a ticket that expired) or a book reset makes a new record, as the Go   *)
(* code's random ids do.                                                   *)
(*                                                                         *)
(* Each Fix* constant switches one fix on; with all of them FALSE the      *)
(* model is the code before this change (see the Bug*.cfg files).          *)
(*                                                                         *)
(* Not modelled: exact CDP and Chromium behaviour (a continued request is  *)
(* assumed to reach the browser-session stage, or not, as one step), time *)
(* beyond the order of events (the 30 s grace is the step GraceElapse,     *)
(* which waits until the ended sandbox's agent has flushed or is gone,     *)
(* the timing holdCloseGrace is chosen for), MaxPending and RecordLimit,   *)
(* and the held webhook (only the decided one).                            *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    Req,              \* requests the page makes, as strings
    BrowserOnly,      \* those that pause only at the browser-session stage
    Collide,          \* TRUE: all requests share one ticket key
    Approvers,        \* who calls the decide API: "api" (also dashboard, live view), "mcp"
    McpApprove,       \* mcpApprove: the MCP tool may approve, not only reject
    OnTimeoutApprove, \* onTimeout: approve (TRUE) or reject (FALSE)
    Projects,         \* projects an approver may address
    MaxCrash,         \* agent crashes and lost sandboxes, in all
    CrashReleases,    \* a dropped CDP connection lets held requests go (documented gap)
    Expiry,           \* tickets may expire (30 s) before the browser stage
    FixSealCheckpoint,\* the checkpoint seals the agent before the snapshot
    FixSealEnd,       \* finish seals the agent before the session is marked ended
    FixRequeue,       \* a report that fails five times is kept, not dropped
    FixCaptureWho,    \* a report is posted as the session it was made in
    FixDrainReports,  \* the checkpoint seal waits until every report is stored
    FixHoldBack       \* a checkpoint-sealed book holds back new records

Copies   == {"src", "fork"}
Sessions == {"S", "F"}
Owner    == [c \in Copies |-> IF c = "src" THEN "S" ELSE "F"]   \* whose sandbox it is
AgentOf(s) == IF s = "S" THEN "src" ELSE "fork"                 \* where AgentURL points
Proj     == [s \in Sessions |-> "p1"]                           \* a fork stays in its project
Key(r)   == IF Collide THEN "k" ELSE r                          \* frame, method, URL, body digest
Decided  == {"approved", "rejected", "gone", "blocked"}
Status   == {"none", "pending"} \cup Decided
Ids      == Req \X {0, 1} \X {0, 1} \X Copies
NoId     == <<"-", 0, 0, "src">>
NoRep    == [id |-> NoId, st |-> "none", g |-> 0, s |-> "S", ok |-> FALSE]

ASSUME /\ BrowserOnly \subseteq Req
       /\ "p1" \in Projects
       /\ MaxCrash \in Nat

VARIABLES
    sess,     \* store: session status, "none" (not created), "running", "ended"
    grace,    \* the 30 s since the session ended have passed
    alive,    \* the copy's sandbox runs (restored, not removed, not lost)
    who,      \* the identity the copy's agent has (st.who)
    gen,      \* safeHold.gen: bumped by reset
    sealed,   \* the book refuses new holds: "", "checkpoint" or "session_end"
    back,     \* Book.back: records made under a checkpoint seal, not yet reported
    bk,       \* Book: status of the current record of each request
    by,       \* Book: decidedBy of that record
    rel,      \* the paused request: none, held, browser, sent, failed
    epoch,    \* re-holds of the request in this copy (bounded at 1)
    org,      \* the copy that made the current record
    tix,      \* safeHold.tickets: [k |-> key, id |-> the approval that made it]
    q,        \* safeHold.reports channel and overflow, as a set (any order, kept per record)
    fly,      \* the report safeHold.run is sending now; ok: passed h.current
    store,    \* control-plane safe_actions rows, per session and action id
    hooks,    \* session.action.decided webhooks sent, per session and action id
    sendLog,  \* history: every request sent, with the approval it went out on
    wins,     \* history: every decision that moved a record out of pending
    crashes,
    forked

vars == <<sess, grace, alive, who, gen, sealed, back, bk, by, rel, epoch, org, tix, q,
          fly, store, hooks, sendLog, wins, crashes, forked>>

Id(c, r)       == <<r, epoch[c][r], gen[c], org[c][r]>>
Ended(c)       == sess[who[c]] = "ended"
Rep(c, id, st) == [id |-> id, st |-> st, g |-> gen[c], s |-> who[c], ok |-> FALSE]
\* Queue a report, superseding an older one for the same action: the store
\* keeps a decision against a later pending, and an action is decided once
\* per book, so only the newest report of each action can change a row.
Enq(Q, m)      == {x \in Q : x.id # m.id} \cup {m}
Sent(c, r, id) == [r |-> r, c |-> c, id |-> id]
Win(c, r, ap, b) == [id |-> Id(c, r), c |-> c, ap |-> ap, by |-> b, s |-> who[c], ended |-> Ended(c)]
By(a)          == IF a \in Approvers THEN "person" ELSE a   \* who decided, as the model keeps it
Accepts(s)     == sess[s] \in {"running", "ended"}   \* api.receiveAction: live, or within downloadWindow

\* store.PutSafeAction: a decided row keeps its decision; ActionStored sends
\* the decided webhook when a row first leaves pending.
Put(s, id, st) ==
    /\ store' = [store EXCEPT ![s][id] = IF @ \in Decided THEN @ ELSE st]
    /\ hooks' = [hooks EXCEPT ![s][id] = @ + IF store[s][id] \notin Decided /\ st \in Decided THEN 1 ELSE 0]

TypeOK ==
    /\ sess \in [Sessions -> {"none", "running", "ended"}]
    /\ alive \in [Copies -> BOOLEAN] /\ who \in [Copies -> Sessions]
    /\ bk \in [Copies -> [Req -> Status]]
    /\ rel \in [Copies -> [Req -> {"none", "held", "browser", "sent", "failed"}]]
    /\ store \in [Sessions -> [Ids -> Status]]
    /\ crashes \in 0..MaxCrash

Init ==
    /\ sess = [s \in Sessions |-> IF s = "S" THEN "running" ELSE "none"]
    /\ grace = [s \in Sessions |-> FALSE]
    /\ alive = [c \in Copies |-> c = "src"]
    /\ who = [c \in Copies |-> "S"]
    /\ gen = [c \in Copies |-> 0]
    /\ sealed = [c \in Copies |-> ""]
    /\ back = [c \in Copies |-> {}]
    /\ bk = [c \in Copies |-> [r \in Req |-> "none"]]
    /\ by = [c \in Copies |-> [r \in Req |-> ""]]
    /\ rel = [c \in Copies |-> [r \in Req |-> "none"]]
    /\ epoch = [c \in Copies |-> [r \in Req |-> 0]]
    /\ org = [c \in Copies |-> [r \in Req |-> "src"]]
    /\ tix = [c \in Copies |-> {}]
    /\ q = [c \in Copies |-> {}]
    /\ fly = [c \in Copies |-> NoRep]
    /\ store = [s \in Sessions |-> [id \in Ids |-> "none"]]
    /\ hooks = [s \in Sessions |-> [id \in Ids |-> 0]]
    /\ sendLog = {} /\ wins = {} /\ crashes = 0 /\ forked = FALSE

\* Book.Decide: the one decision; Release.Continue (cdpRelease.Continue adds
\* a ticket at the target stage) or Release.Fail; then the report.
Decide(c, r, ap, b) ==
    /\ bk[c][r] = "pending"
    /\ bk' = [bk EXCEPT ![c][r] = IF ap THEN "approved" ELSE "rejected"]
    /\ by' = [by EXCEPT ![c][r] = b]
    /\ rel' = [rel EXCEPT ![c][r] = IF ~ap THEN "failed" ELSE IF r \in BrowserOnly THEN "sent" ELSE "browser"]
    /\ tix' = IF ap /\ r \notin BrowserOnly
                THEN [tix EXCEPT ![c] = @ \cup {[k |-> Key(r), id |-> Id(c, r)]}] ELSE tix
    /\ sendLog' = IF ap /\ r \in BrowserOnly THEN sendLog \cup {Sent(c, r, Id(c, r))} ELSE sendLog
    /\ wins' = wins \cup {Win(c, r, ap, b)}
    /\ q' = [q EXCEPT ![c] = Enq(@, Rep(c, Id(c, r), IF ap THEN "approved" ELSE "rejected"))]

\* Book.Seal, from safeHold.serveSeal (POST /v1/x/seal): reject every
\* pending hold and refuse new ones.
SealBk(c, P)  == [r \in Req |-> IF r \in P THEN "rejected" ELSE bk[c][r]]
SealBy(c, P, b) == [r \in Req |-> IF r \in P THEN b ELSE by[c][r]]
SealRel(c, P) == [r \in Req |-> IF r \in P THEN "failed" ELSE rel[c][r]]
SealQ(c, P)   == {x \in q[c] : \A r \in P : x.id # Id(c, r)} \cup {Rep(c, Id(c, r), "rejected") : r \in P}
SealWins(c, P, b) == wins \cup {Win(c, r, FALSE, b) : r \in P}
Pend(c)       == {r \in Req : bk[c][r] = "pending"}
\* Book.Hold's report of a new record m: a book sealed by a checkpoint keeps
\* it in back (FixHoldBack), any other queues it.
HoldRep(c, m) ==
    IF FixHoldBack /\ sealed[c] = "checkpoint"
    THEN /\ back' = [back EXCEPT ![c] = Enq(@, m)] /\ q' = q
    ELSE /\ q' = [q EXCEPT ![c] = Enq(@, m)] /\ back' = back

-----------------------------------------------------------------------------
(* The page and the agent's interceptor *)

\* navigation.go paused -> safeHold.intercept -> Book.Hold. A browser-only
\* request whose key has a ticket goes out on it (intercept consumes tickets
\* at the browser stage only); otherwise it is held, or refused by a sealed
\* book. (A Block verdict fails the request at once and is not modelled.)
Hold(r) ==
    /\ alive["src"] /\ who["src"] = "S" /\ sess["S"] = "running"
    /\ rel["src"][r] = "none"
    /\ \/ \E t \in tix["src"] :
            /\ r \in BrowserOnly /\ t.k = Key(r)
            /\ tix' = [tix EXCEPT !["src"] = @ \ {t}]
            /\ rel' = [rel EXCEPT !["src"][r] = "sent"]
            /\ sendLog' = sendLog \cup {Sent("src", r, t.id)}
            /\ UNCHANGED <<bk, by, q, back>>
       \/ /\ ~(r \in BrowserOnly /\ \E t \in tix["src"] : t.k = Key(r))
          /\ LET st == IF sealed["src"] # "" THEN "rejected" ELSE "pending"
             IN /\ bk' = [bk EXCEPT !["src"][r] = st]
                /\ by' = [by EXCEPT !["src"][r] = IF st = "pending" THEN "" ELSE "seal"]
                /\ rel' = [rel EXCEPT !["src"][r] = IF st = "pending" THEN "held" ELSE "failed"]
                /\ HoldRep("src", Rep("src", Id("src", r), st))
          /\ UNCHANGED <<tix, sendLog>>
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, epoch, org, fly, store, hooks, wins, crashes, forked>>

\* navigation.go paused at the browser session -> safeHold.intercept: the
\* approved request's ticket lets it go once; with no ticket (expired, or
\* taken by an identical request) it is held again as a new record.
BrowserStage(c, r) ==
    /\ alive[c] /\ rel[c][r] = "browser"
    /\ \/ \E t \in tix[c] :
            /\ t.k = Key(r)
            /\ tix' = [tix EXCEPT ![c] = @ \ {t}]
            /\ rel' = [rel EXCEPT ![c][r] = "sent"]
            /\ sendLog' = sendLog \cup {Sent(c, r, t.id)}
            /\ UNCHANGED <<bk, by, epoch, org, q, back>>
       \/ /\ ~\E t \in tix[c] : t.k = Key(r)
          /\ epoch[c][r] = 0
          /\ LET st == IF sealed[c] # "" THEN "rejected" ELSE "pending"
                 nid == <<r, 1, gen[c], c>>
             IN /\ epoch' = [epoch EXCEPT ![c][r] = 1]
                /\ org' = [org EXCEPT ![c][r] = c]
                /\ bk' = [bk EXCEPT ![c][r] = st]
                /\ by' = [by EXCEPT ![c][r] = IF st = "pending" THEN "" ELSE "seal"]
                /\ rel' = [rel EXCEPT ![c][r] = IF st = "pending" THEN "held" ELSE "failed"]
                /\ HoldRep(c, Rep(c, nid, st))
          /\ UNCHANGED <<tix, sendLog>>
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, fly, store, hooks, wins, crashes, forked>>

\* safeHold.ticket expiry (30 s), for a first-hold ticket.
TicketExpire(c) ==
    /\ Expiry
    /\ \E t \in tix[c] : t.id[2] = 0 /\ tix' = [tix EXCEPT ![c] = @ \ {t}]
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, bk, by, rel, epoch, org, q, fly,
                   store, hooks, sendLog, wins, crashes, forked>>

\* Book.Hold's time.AfterFunc -> Book.Decide(By: "timeout"). It runs in the
\* agent whatever the control plane thinks of the session.
Timeout(c, r) ==
    /\ alive[c]
    /\ Decide(c, r, OnTimeoutApprove, "timeout")
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, epoch, org, fly, store, hooks, crashes, forked>>

\* navigation.go detachedFromTarget -> safeHold.detached -> Book.Detach.
Detach(c, r) ==
    /\ alive[c] /\ bk[c][r] = "pending"
    /\ bk' = [bk EXCEPT ![c][r] = "gone"]
    /\ by' = [by EXCEPT ![c][r] = "browser"]
    /\ rel' = [rel EXCEPT ![c][r] = "failed"]
    /\ q' = [q EXCEPT ![c] = Enq(@, Rep(c, Id(c, r), "gone"))]
    /\ wins' = wins \cup {Win(c, r, FALSE, "browser")}
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, epoch, org, tix, fly, store, hooks, sendLog, crashes, forked>>

\* The agent process crashes and restarts: the book, tickets and queue are
\* memory only. The held requests fail, or go (CrashReleases). Not
\* modelled: a fork's agent crashing before its rebind, which restarts with
\* no seal and the parent's identity (docs/safe-actions.md, known gaps).
Crash(c) ==
    /\ crashes < MaxCrash /\ alive[c]
    /\ c = "fork" => who["fork"] = "F"
    /\ LET out == IF CrashReleases THEN "sent" ELSE "failed"
           F == {r \in Req : rel[c][r] \in {"held", "browser"}}
       IN /\ rel' = [rel EXCEPT ![c] = [r \in Req |-> IF r \in F THEN out ELSE rel[c][r]]]
          /\ sendLog' = IF CrashReleases THEN sendLog \cup {Sent(c, r, NoId) : r \in F} ELSE sendLog
    /\ bk' = [bk EXCEPT ![c] = [r \in Req |-> "none"]]
    /\ by' = [by EXCEPT ![c] = [r \in Req |-> ""]]
    /\ tix' = [tix EXCEPT ![c] = {}]
    /\ q' = [q EXCEPT ![c] = {}]
    /\ fly' = [fly EXCEPT ![c] = NoRep]
    /\ sealed' = [sealed EXCEPT ![c] = ""]
    /\ back' = [back EXCEPT ![c] = {}]
    /\ crashes' = crashes + 1
    /\ UNCHANGED <<sess, grace, alive, who, gen, epoch, org, store, hooks, wins, forked>>

-----------------------------------------------------------------------------
(* Approvers *)

\* api.decide (API, dashboard, live view, MCP) -> session.DecideAction ->
\* the agent's POST /v1/actions/{id} -> Book.Decide; then PutSafeAction.
\* The session is found only in its own project (db.Get), DecideAction
\* needs it running, and the agent at its AgentURL answers only to its own
\* token. The answer may be lost (a replica dies, the network drops it): then
\* nothing is stored here and the agent's report stores it. A decision on a
\* record that is not pending changes nothing and answers 409 naming the
\* decision and who made it.
ApproverDecide(a, p, s, r, ap, lost) ==
    LET c == AgentOf(s) IN
    /\ sess[s] = "running" /\ p = Proj[s]
    /\ ap => (a # "mcp" \/ McpApprove)
    /\ alive[c] /\ who[c] = s
    /\ Decide(c, r, ap, By(a))
    /\ IF lost THEN UNCHANGED <<store, hooks>>
              ELSE Put(s, Id(c, r), IF ap THEN "approved" ELSE "rejected")
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, epoch, org, fly, crashes, forked>>

-----------------------------------------------------------------------------
(* The report path: safeHold.run, post, api.receiveAction *)

\* safeHold.next takes a report (the queue, then the overflow) and
\* safeHold.current drops it if it is from before a reset. post reads the
\* identity later (PostTo), so a rebind can come in between.
Pick(c) ==
    /\ alive[c] /\ fly[c] = NoRep
    /\ \E m \in q[c] : /\ fly' = [fly EXCEPT ![c] = IF m.g = gen[c] THEN [m EXCEPT !.ok = TRUE] ELSE NoRep]
                       /\ q' = [q EXCEPT ![c] = @ \ {m}]
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, bk, by, rel, epoch, org, tix,
                   store, hooks, sendLog, wins, crashes, forked>>

\* safeHold.post as it was read st.who when it sent (FixCaptureWho: it posts
\* as queuedReport.to, the identity taken in safeHold.enqueue).
PostTo(c) == IF FixCaptureWho THEN fly[c].s ELSE who[c]

\* A report stored but whose answer is lost is sent again; storing the same
\* report twice is the same as once (Put is idempotent), so that is not a
\* separate action. A failed attempt is a step that changes nothing.
PostOK(c) ==
    /\ alive[c] /\ fly[c].ok /\ Accepts(PostTo(c))
    /\ Put(PostTo(c), fly[c].id, fly[c].st)
    /\ fly' = [fly EXCEPT ![c] = NoRep]
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, bk, by, rel, epoch, org, tix, q,
                   sendLog, wins, crashes, forked>>

\* safeHold.run gave up after the fifth failed attempt (FixRequeue:
\* safeHold.requeue puts the report back and it is tried again).
PostDrop(c) ==
    /\ ~FixRequeue /\ alive[c] /\ fly[c].ok
    /\ fly' = [fly EXCEPT ![c] = NoRep]
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, bk, by, rel, epoch, org, tix, q,
                   store, hooks, sendLog, wins, crashes, forked>>

-----------------------------------------------------------------------------
(* Session end, removal, the leader sweep *)

\* lifecycle.go finish: FinishOwned marks the session ended (FixSealEnd:
\* Service.sealOnEnd seals the agent first). "lost": the sandbox died with
\* its agent.
EndSession(s, kind) ==
    LET c == AgentOf(s) IN
    /\ sess[s] = "running"
    /\ sess' = [sess EXCEPT ![s] = "ended"]
    /\ \/ /\ kind = "clean"
          /\ IF FixSealEnd /\ alive[c] /\ who[c] = s
               THEN /\ bk' = [bk EXCEPT ![c] = SealBk(c, Pend(c))]
                    /\ by' = [by EXCEPT ![c] = SealBy(c, Pend(c), "session_end")]
                    /\ rel' = [rel EXCEPT ![c] = SealRel(c, Pend(c))]
                    /\ q' = [q EXCEPT ![c] = SealQ(c, Pend(c))]
                    /\ wins' = SealWins(c, Pend(c), "session_end")
                    /\ sealed' = [sealed EXCEPT ![c] = "session_end"]
               ELSE UNCHANGED <<bk, by, rel, q, wins, sealed>>
          /\ UNCHANGED <<alive, fly, crashes>>
       \/ /\ kind = "lost" /\ crashes < MaxCrash /\ alive[c]
          /\ alive' = [alive EXCEPT ![c] = FALSE]
          /\ rel' = [rel EXCEPT ![c] = [r \in Req |-> IF rel[c][r] \in {"held", "browser"} THEN "failed" ELSE rel[c][r]]]
          /\ q' = [q EXCEPT ![c] = {}]
          /\ fly' = [fly EXCEPT ![c] = NoRep]
          /\ crashes' = crashes + 1
          /\ UNCHANGED <<bk, by, wins, sealed>>
    /\ UNCHANGED <<grace, who, gen, back, epoch, org, tix, store, hooks, sendLog, forked>>

\* finish: saveState flushes the agent's queue, then rt.Remove (retried by
\* the leader sweep's clean). The removal may lag past the grace.
Remove(c) ==
    /\ alive[c] /\ sess[Owner[c]] = "ended" /\ q[c] = {} /\ fly[c] = NoRep
    /\ alive' = [alive EXCEPT ![c] = FALSE]
    /\ rel' = [rel EXCEPT ![c] = [r \in Req |-> IF rel[c][r] \in {"held", "browser"} THEN "failed" ELSE rel[c][r]]]
    /\ UNCHANGED <<sess, grace, who, gen, sealed, back, bk, by, epoch, org, tix, q, fly,
                   store, hooks, sendLog, wins, crashes, forked>>

\* holdCloseGrace: 30 s after the end, by when the ended sandbox's agent has
\* flushed its queue (saveState waits 15 s) or is gone.
GraceElapse(s) ==
    LET c == AgentOf(s) IN
    /\ sess[s] = "ended" /\ ~grace[s]
    /\ ~alive[c] \/ who[c] # s \/ (q[c] = {} /\ fly[c] = NoRep)
    /\ grace' = [grace EXCEPT ![s] = TRUE]
    /\ UNCHANGED <<sess, alive, who, gen, sealed, back, bk, by, rel, epoch, org, tix, q, fly,
                   store, hooks, sendLog, wins, crashes, forked>>

\* replicas.go leaderSweep -> session.closeEndedHolds ->
\* store.CloseEndedSafeActions (one leader, under the advisory lock).
Sweep(s) ==
    /\ grace[s] /\ \E id \in Ids : store[s][id] = "pending"
    /\ store' = [store EXCEPT ![s] = [id \in Ids |->
                   IF store[s][id] = "pending" THEN (IF OnTimeoutApprove THEN "gone" ELSE "rejected")
                   ELSE store[s][id]]]
    /\ hooks' = [hooks EXCEPT ![s] = [id \in Ids |-> hooks[s][id] + IF store[s][id] = "pending" THEN 1 ELSE 0]]
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, back, bk, by, rel, epoch, org, tix, q, fly,
                   sendLog, wins, crashes, forked>>

-----------------------------------------------------------------------------
(* Checkpoint and fork *)

\* session.Checkpoint, FixSealCheckpoint: Service.sealHolds seals the agent
\* (Book.Seal rejects what is pending and refuses new holds as "checkpoint").
CpSeal ==
    /\ FixSealCheckpoint
    /\ sess["S"] = "running" /\ ~forked /\ alive["src"] /\ sealed["src"] = ""
    /\ bk' = [bk EXCEPT !["src"] = SealBk("src", Pend("src"))]
    /\ by' = [by EXCEPT !["src"] = SealBy("src", Pend("src"), "checkpoint")]
    /\ rel' = [rel EXCEPT !["src"] = SealRel("src", Pend("src"))]
    /\ q' = [q EXCEPT !["src"] = SealQ("src", Pend("src"))]
    /\ wins' = SealWins("src", Pend("src"), "checkpoint")
    /\ sealed' = [sealed EXCEPT !["src"] = "checkpoint"]
    /\ UNCHANGED <<sess, grace, alive, who, gen, back, epoch, org, tix, fly, store, hooks,
                   sendLog, crashes, forked>>

\* The seal timed out (safeHold.drained) or the snapshot failed: the control
\* plane unseals, and Book.Unseal lifts only a checkpoint's seal and reports
\* the records it held back.
CpUnseal ==
    /\ sess["S"] = "running" /\ ~forked /\ alive["src"] /\ sealed["src"] = "checkpoint"
    /\ sealed' = [sealed EXCEPT !["src"] = ""]
    /\ q' = [q EXCEPT !["src"] = {x \in @ : \A y \in back["src"] : x.id # y.id} \cup back["src"]]
    /\ back' = [back EXCEPT !["src"] = {}]
    /\ UNCHANGED <<sess, grace, alive, who, gen, bk, by, rel, epoch, org, tix, fly, store, hooks,
                   sendLog, wins, crashes, forked>>

\* cp.Checkpoint: a memory snapshot of the sandbox, agent and book included.
\* On Modal it ends the source sandbox: what its agent had not reported is
\* lost, and its paused requests go nowhere. The session ends after it
\* (EndSession). With FixSealCheckpoint the seal answered first, which
\* (safeHold.drained) waits until no released request still holds a
\* ticket and, with FixDrainReports, until every report is stored.
Snapshot ==
    /\ sess["S"] = "running" /\ ~forked /\ alive["src"]
    /\ FixSealCheckpoint => sealed["src"] = "checkpoint" /\ tix["src"] = {}
    /\ FixDrainReports => q["src"] = {} /\ fly["src"] = NoRep
    /\ bk' = [bk EXCEPT !["fork"] = bk["src"]]
    /\ by' = [by EXCEPT !["fork"] = by["src"]]
    /\ rel' = [rel EXCEPT !["fork"] = rel["src"],
                         !["src"] = [r \in Req |-> IF rel["src"][r] \in {"held", "browser"} THEN "failed" ELSE rel["src"][r]]]
    /\ q' = [q EXCEPT !["fork"] = q["src"], !["src"] = {}]
    /\ fly' = [fly EXCEPT !["fork"] = fly["src"], !["src"] = NoRep]
    /\ sealed' = [sealed EXCEPT !["fork"] = sealed["src"]]
    /\ back' = [back EXCEPT !["fork"] = back["src"]]
    /\ tix' = [tix EXCEPT !["fork"] = tix["src"]]
    /\ epoch' = [epoch EXCEPT !["fork"] = epoch["src"]]
    /\ org' = [org EXCEPT !["fork"] = org["src"]]
    /\ who' = [who EXCEPT !["fork"] = "S"]
    /\ gen' = [gen EXCEPT !["fork"] = gen["src"]]
    /\ alive' = [alive EXCEPT !["src"] = FALSE]
    /\ forked' = TRUE
    /\ UNCHANGED <<sess, grace, store, hooks, sendLog, wins, crashes>>

\* session.Fork: the restored copy runs (its timers too) as session F.
ForkStart ==
    /\ forked /\ sess["F"] = "none"
    /\ sess' = [sess EXCEPT !["F"] = "running"]
    /\ alive' = [alive EXCEPT !["fork"] = TRUE]
    /\ UNCHANGED <<grace, who, gen, sealed, back, bk, by, rel, epoch, org, tix, q, fly,
                   store, hooks, sendLog, wins, crashes, forked>>

\* The fork's own page makes a request, before or after the rebind: held,
\* or refused by the seal it was restored with.
HoldFork(r) ==
    /\ alive["fork"] /\ sess["F"] = "running"
    /\ rel["fork"][r] = "none"
    /\ LET st == IF sealed["fork"] # "" THEN "rejected" ELSE "pending"
           nid == <<r, epoch["fork"][r], gen["fork"], "fork">>
       IN /\ org' = [org EXCEPT !["fork"][r] = "fork"]
          /\ bk' = [bk EXCEPT !["fork"][r] = st]
          /\ by' = [by EXCEPT !["fork"][r] = IF st = "pending" THEN "" ELSE "seal"]
          /\ rel' = [rel EXCEPT !["fork"][r] = IF st = "pending" THEN "held" ELSE "failed"]
          /\ HoldRep("fork", [id |-> nid, st |-> st, g |-> gen["fork"], s |-> who["fork"], ok |-> FALSE])
    /\ UNCHANGED <<sess, grace, alive, who, gen, sealed, epoch, tix, fly, store, hooks, sendLog,
                   wins, crashes, forked>>

\* claim.go rebind (retried until the tunnel answers): safeHold.resetAs
\* (Book.Reset fails what is pending, forgets every record, held back ones
\* included; tickets cleared; gen++ with st.setIdentity; then Book.Lift
\* lifts the seal).
Rebind ==
    /\ alive["fork"] /\ who["fork"] = "S" /\ sess["F"] = "running"
    /\ rel' = [rel EXCEPT !["fork"] = [r \in Req |-> IF bk["fork"][r] = "pending" THEN "failed" ELSE rel["fork"][r]]]
    /\ bk' = [bk EXCEPT !["fork"] = [r \in Req |-> "none"]]
    /\ by' = [by EXCEPT !["fork"] = [r \in Req |-> ""]]
    /\ epoch' = [epoch EXCEPT !["fork"] = [r \in Req |-> 0]]
    /\ org' = [org EXCEPT !["fork"] = [r \in Req |-> "fork"]]
    /\ tix' = [tix EXCEPT !["fork"] = {}]
    /\ q' = [q EXCEPT !["fork"] = {}]
    /\ back' = [back EXCEPT !["fork"] = {}]
    /\ gen' = [gen EXCEPT !["fork"] = 1]
    /\ sealed' = [sealed EXCEPT !["fork"] = ""]
    /\ who' = [who EXCEPT !["fork"] = "F"]
    /\ UNCHANGED <<sess, grace, alive, fly, store, hooks, sendLog, wins, crashes, forked>>

-----------------------------------------------------------------------------
Next ==
    \/ \E r \in Req : Hold(r) \/ HoldFork(r)
    \/ \E c \in Copies, r \in Req : Timeout(c, r) \/ Detach(c, r) \/ BrowserStage(c, r)
    \/ \E a \in Approvers, p \in Projects, s \in Sessions, r \in Req, ap, lost \in BOOLEAN :
         ApproverDecide(a, p, s, r, ap, lost)
    \/ \E c \in Copies : TicketExpire(c) \/ Crash(c) \/ Pick(c) \/ PostOK(c) \/ PostDrop(c) \/ Remove(c)
    \/ \E s \in Sessions, kind \in {"clean", "lost"} : EndSession(s, kind)
    \/ \E s \in Sessions : GraceElapse(s) \/ Sweep(s)
    \/ CpSeal \/ CpUnseal \/ Snapshot \/ ForkStart \/ Rebind

\* Timers fire, reports get through when the network lets them, removal and
\* the sweep run, and every session ends (sessions have a maximum length).
Fairness ==
    /\ \A c \in Copies, r \in Req : WF_vars(Timeout(c, r)) /\ WF_vars(BrowserStage(c, r))
    /\ \A c \in Copies : WF_vars(Pick(c)) /\ WF_vars(PostOK(c)) /\ WF_vars(Remove(c))
    /\ \A s \in Sessions : WF_vars(EndSession(s, "clean")) /\ WF_vars(GraceElapse(s)) /\ WF_vars(Sweep(s))

Spec == Init /\ [][Next]_vars /\ Fairness

-----------------------------------------------------------------------------
(* Properties *)

ApprovedIds == {w.id : w \in {x \in wins : x.ap}}

\* One approval releases at most one send of the request.
NoDoubleSend == \A id \in Ids : Cardinality({e \in sendLog : e.id = id}) <= 1

\* Every send goes out on an approval (a person's, or the timeout's with
\* onTimeout approve).
NoSendWithoutApproval == \A e \in sendLog : e.id \in ApprovedIds

\* No action that was rejected, anywhere, is sent.
NoSendAfterReject == \A e \in sendLog : ~\E w \in wins : w.id = e.id /\ ~w.ap

\* No request is released by a decision made after its session ended.
NoSendAfterSessionEnd == \A w \in wins : w.ap => ~w.ended

\* One decision per action across every copy of the book; a later call gets
\* 409 naming the decision and who made it.
DecidedOnce ==
    /\ \A id \in Ids : Cardinality({w \in wins : w.id = id}) <= 1
    /\ \A c \in Copies, r \in Req : bk[c][r] \in Decided => by[c][r] # ""

\* At most one decided webhook per action.
WebhookOnce == \A s \in Sessions, id \in Ids : hooks[s][id] <= 1

\* A person's decision releases only the session's own request, and a
\* session's rows hold only its own actions: S's were made by the source
\* copy in generation 0, F's by the fork after its rebind (generation 1).
NoCrossRelease ==
    /\ \A w \in wins : w.by = "person" => w.s = Owner[w.c]
    /\ \A id \in Ids : /\ store["F"][id] # "none" => id[3] = 1 /\ id[4] = "fork"
                       /\ store["S"][id] # "none" => id[3] = 0 /\ id[4] = "src"

\* The approver's record shows the request that is sent: the ticket key is
\* the frame, method, URL and body digest.
RecordMatchesSent == \A e \in sendLog : e.id = NoId \/ Key(e.r) = Key(e.id[1])

\* A stored "rejected" or "gone" is true: that action was never sent.
\* (Not after a crash, which loses the agent's unsent reports.)
StoredTrue ==
    crashes = 0 =>
        \A s \in Sessions, id \in Ids :
            store[s][id] \in {"rejected", "gone"} => ~\E e \in sendLog : e.id = id

\* Every stored pending action is closed, each with its one decided webhook,
\* and no hold stays pending in a running agent (its timer ends it, so
\* holdAwakeLimit, MaxTimeout + 5 min, never has to). Every behaviour quiesces
\* (sessions end), so "eventually for ever" is the same as "each one, in the
\* end" here, and is cheaper for TLC.
EventuallyClosed  == <>[](\A s \in Sessions, id \in Ids : store[s][id] # "pending")
WebhookEventually == <>[](\A s \in Sessions, id \in Ids : store[s][id] # "none" => hooks[s][id] = 1)
BoundedAwake      == <>[](\A c \in Copies, r \in Req : alive[c] => bk[c][r] # "pending")
=============================================================================
