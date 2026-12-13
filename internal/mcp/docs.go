package mcp

const askNote = `Anything aimed at another session asks the user first: AoE shows the request with the full message in your transcript, and the call waits up to 5 minutes for the answer. Allowed, it is done and the result comes back in this call; denied or unanswered, nothing happens. After a denial do not ask again for the same thing unless the user tells you to.`

const addDescription = `Schedule a persistent, reboot-safe wakeup message to an AoE session, once ("when") or on a recurring schedule ("calendar"). Use it instead of sleep loops, Monitor or ScheduleWakeup whenever the wait is longer than the session might live, spans a reboot, or targets a clock time. Not for in-turn polling of fast-changing state (use pr-watch or the long-running jobs tool for events).

Exactly one of "when" or "calendar". "when" is anything GNU date -d accepts ("tomorrow 09:00", "next monday 10:00", "now + 2 hours", "2026-10-06 14:30"), local time zone, must be in the future. "calendar" is a systemd OnCalendar= spec ("Mon..Fri 09:00", "Mon 10:00", "*-*-01 08:00", "hourly"); a recurring wakeup runs until cancelled, so when its purpose is fulfilled the woken session should cancel its own id (the id is in the message prefix). Prefer one recurring wakeup over re-scheduling a one-shot each time.

Without "session" the wakeup targets the calling session and is created immediately. A "session" naming another session (id or exact title) asks the user first. ` + askNote + `

"conditions" (units, e.g. ["work.target"]) delivers only while every unit is active, checked at fire time; use work.target for anything work-related so it does not wake sessions on weekends or days off. A failed condition defers the delivery until the unit next starts (one catch-up however many runs were missed). "limits" (e.g. ["weekly>90@claude"]) delivers only while the Claude usage limit is in range: WINDOW OP PERCENT[@ACCOUNT], WINDOW session (5-hour) or weekly, OP one of > >= < <=, PERCENT the share used. A recurring run below the filter is skipped; a one-shot is held and retried (15 min, then hourly). Missing or stale usage data delivers anyway with a note.

The message lands as a new prompt prefixed "[Scheduled wakeup <id>, set <time>]" or "[Recurring wakeup <id> (<spec>)]". The woken session keeps its history, so keep the message to at most two sentences naming the task; never paste background or procedure. For a multi-step procedure write it to a file in your persistent workdir (tool "workdir") and make the message "Follow <path>". No customer names or IDs in the message: it is persisted. Everything the woken session relies on must live on persistent storage, never /tmp, /run or /dev/shm.`

const listDescription = `List your own pending wakeups, soonest first. Other sessions' wakeups are never shown.`

const editDescription = `Change one of your pending wakeups in place (keeps id and run counters) instead of cancel + add. Only the fields you pass change: "message", "when" (also turns a recurring wakeup into a one-shot), "calendar" (also turns a one-shot into a recurring one), "conditions" (replaces the unit list), "limits" (replaces the limit filters), "no_limits", "no_conditions" (drops units and limits). Changing the schedule or conditions resets a pending deferral. "new_session" retargets the wakeup to another session; that, like any change to another session's wakeup ("session" naming that session), asks the user first. ` + askNote

const cancelDescription = `Cancel your own pending wakeups ("ids", or one "id"), one-shot or recurring. To cancel another session's wakeup pass "session" naming that session plus exactly one id; that asks the user first. ` + askNote

const fireDescription = `Deliver one of your pending wakeups right now, as if it came due (conditions and limit filters still apply). For another session's wakeup pass "session" naming it; that asks the user first. ` + askNote

const workdirDescription = `Create and return your session's persistent work directory for scripts, inputs and outputs a wakeup relies on. It survives reboots and is not cleaned up automatically; remove it when no longer needed. Only your own session's directory.`
