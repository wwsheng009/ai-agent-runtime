import {
  emptyParkedTurnState,
  selectParkedTurn,
  applyParkedTurnEvent,
} from "../../../frontend/src/lib/parked-turn/events.ts"

function send(state, type, phase, extra) {
  const next = applyParkedTurnEvent(state, {
    type, session_id: "parent",
    payload: { turn_id: "audit", turn_phase: phase, ...extra },
  })
  console.log(type, phase, "parked =", Boolean(selectParkedTurn(next, "parent")))
  return next
}

const blank = emptyParkedTurnState()
let state = send(blank, "parent.turn.waiting", "waiting", {final:false})
state = send(state, "session_end", "waiting", {final:false})
state = send(state, "parent.turn.attention_required", "attention_required", {final:false})
const old = send(blank, "turn.suspended", "waiting", {obligation_count:1})
state = send(old, "session_start", "running", {mailbox_resume:true})
state = send(state, "parent.turn.finalized", "finalized", {final:true})
state = send(state, "session_end", "finalized", {final:true})
send(old, "turn.resumed", "running")
