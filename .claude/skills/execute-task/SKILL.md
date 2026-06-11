---
name: execute-task
description: >-
  Execute ONE numbered task from docs/roadmap.md under a strict, auditable per-task protocol
  (read all related code → read docs → verify online → write a plan+test file → implement → test →
  adversarial review by ONE subagent whose findings I verify myself → commit → write a results file →
  mark it done in roadmap). Use this whenever about to work on a specific roadmap task — e.g. the user says
  "do 0.1", "implement 4.3", "next roadmap task", "start the stand task", "work on the roadmap", or names
  any N.M task — and more generally whenever they want a single well-scoped change done with maximum rigor
  and a plan→implement→test→review→commit→results→mark-done paper trail instead of a quick patch. The
  protocol is deliberately strict: ONE task per cycle, never a whole phase, never several at once, never
  combined "to go faster", never corner-cut. If you're tempted to skip the plan, skip the online check, or
  batch tasks — that's exactly when this skill applies.
---

# Execute a roadmap task (strict protocol)

This project (neon-operator → the DB layer of the user's platform) executes [docs/roadmap.md](../../../docs/roadmap.md)
tasks under a strict protocol the user mandated. Tasks are numbered `N.M` (фаза.задача) and are **strictly
ordered** — each task assumes only the previous ones are done. The whole point is **rigor and auditability**:
every task leaves a plan file and a results file, and work proceeds **one task at a time** so nothing runs
ahead unreviewed.

The architecture source of truth is the RFC — `docs/rfc-architecture-v1.14.md` (always take the **highest
version present** in `docs/`; older versions are history, not truth). The roadmap references its sections
(§x), stand tasks (D.x) and contracts (E.x).

## The hard rule — one task, no shortcuts

Do **exactly one** `N.M` per cycle. **Never** do a whole phase, **never** start a second task before the
first is finished and written up, **never** merge tasks "to go faster", **never** cut a corner. This isn't
bureaucracy for its own sake: the pacing is what keeps each change small enough to fully understand, plan,
and test — and what gives the user a reviewable checkpoint between every step. If a task turns out to be
secretly several tasks, **stop and say so** (propose a split); don't silently expand scope.

## The cycle (in order — do not reorder or skip)

**1. Read ALL related code.** Everything the task touches, not a sample — the files named in the task, what
calls them, what they call, the specs/CRDs/configs involved. For tasks that lean on upstream Neon behavior,
that includes the pinned upstream sources in `/home/sociopacific/neon`. You cannot plan a change you haven't
fully read; half-read context is how subtle breakage gets shipped.

**2. Read related documentation.** The RFC sections the task references (§x, plus the relevant Прил. D/E/F/G
entries), the task line in `docs/roadmap.md` (and its phase's выходные критерии), `README.md`, `AGENT.md`,
and any upstream Neon docs the task depends on. The RFC already encodes seven review rounds of decisions and
known traps — honor them. **Standing lesson of those rounds: any claim "upstream component does X" must be
backed by a code path in the pin — never by memory or plausibility.**

**3. Verify online — adversarially.** Don't trust stale memory, and don't trust the existing code's choices
either. For every external dependency the task leans on (tool, image, library, API, service), verify TWO
things: (a) is it *current* (version/API/flags), and (b) is it still *alive and the right choice* — actively
maintained, not deprecated, archived, abandoned, or superseded. Search to **disconfirm**, not confirm: ask
"is X dead / deprecated / unmaintained / replaced in <year>", not "how do I use X" — a how-to search
cheerfully returns polished docs for a tool that was archived last month. Treat assumptions inherited from
the code as suspect: "the upstream/e2e uses X" is NOT evidence X is a good choice today — verify it
independently. If a foundational dependency turns out dead, **stop and pick a maintained alternative before
writing the plan** — don't build the foundation on a tombstone. Record what you checked, what you found, and
source links in the plan. (This step exists because it's the easiest to fake: a shallow confirmatory search
feels like diligence while skipping the actual question.)

> **After research — DEFAULT TO DECIDING, NOT ASKING.** If step 3 surfaced several viable
> approaches/tools/dependencies, **pick the best one yourself, record the choice + rejected alternatives in
> the plan, and proceed.** A fork with an obvious recommended option is NOT a reason to stop — that is the
> single most common way this skill is run wrong, and it grinds the whole process to a halt. Only escalate to
> `AskUserQuestion` when genuinely, impassably blocked (see [the hard bar](#surface-decisions-to-the-user--only-when-truly-blocked)).

**4. Write the plan → `docs/plans/N.M.md`.** Before touching anything. It must contain the implementation
plan, explicit **success criteria**, and a **test plan that covers all edge cases** (not just the happy
path). Writing it first forces you to think the change through and gives the user something to catch a flaw
in before it's code. Use the template below.

**5. Implement.** Follow the plan. If reality forces a deviation, that's fine — but note it (you'll record
deviations in the results file), don't quietly drift.

**6. Test per the plan.** Run the test plan from step 4 — every edge case, not a vibe-check. Tests come from
the plan, not invented afterward to match whatever happened. If something can be checked by running it, run
it; don't assert success from reading the diff.

> **After implementing/measuring — record surprises, keep moving.** If results/numbers surprised you or
> exposed a trade-off, write it into the plan/results and proceed with the sensible call. Do NOT stop to ask
> unless it's a truly-blocked case (below).

**7. Adversarial review — ONE subagent hunts the unknown; I verify its findings myself.** Tests green — but
do NOT commit yet. The point of this step is to catch **what you did not think of**. It is worthless —
actively self-deceiving — the moment you turn it into a confirmatory pass.

The mechanism (settled with the user after comparing costs: this replaces the old multi-agent workflow —
one subagent gives comparable quality at ~2.5% of the cost on this model tier):

1. **Launch ONE `general-purpose` subagent** with an **open, adversarial mandate**: *"Find what this change /
   analysis MISSED — the assumption never checked, the edge case never tested, the failure mode never
   modelled, the security/isolation hole, the coupling that silently bites a LATER task (teardown, wake,
   migration, scale, upgrade). Assume the author was overconfident; prove them incomplete. Verify every claim
   about upstream components against the pinned sources in /home/sociopacific/neon. Material findings only —
   no editorial nitpicks; an honest 'no load-bearing findings' is a valid result."* Point it at the changed
   files/docs, the task's plan file, and the relevant RFC sections. Ask for a machine-readable return:
   TITLE / SEVERITY / LOCATION / PROBLEM / FIX per finding + a VERDICT.
2. **Verify every finding yourself** — this is the load-bearing half. Re-read the cited code/RFC/upstream
   source for each finding and rule it CONFIRMED / REFUTED / DOWNGRADED, spot-checking the subagent's own
   source citations (greps against the pin). Never fold in an unverified finding; never discard one without
   re-reading the evidence.
3. **Fold confirmed findings back in** (fix or document → re-run step 6). Proceed only when the hunt surfaces
   nothing load-bearing.

> **HARD RULE: do not hand the subagent your conclusions and ask it to verify them.** "Re-read the source and
> confirm X, Y, Z" is step-6 verification wearing a step-7 costume. The finding you can already name is not
> the point — the one you cannot is. If your review prompt contains your own answer, you have already failed
> the step. Rewrite it as an open mandate. Likewise **do not pre-seed lenses/categories** ("check generation,
> check deletes, check concurrency…") — that re-imports your blind spots as the search structure. Tell it
> what was already found in previous rounds (so it doesn't re-report), never where to look.

**Scale to the blast radius:** a trivial/local edit gets a careful self-review only (no subagent); anything
substantial (new controller/reconciler, data-safety, auth/isolation, multi-file, schema/CRD, **or a
load-bearing gate/measurement whose conclusions later tasks lean on**) gets the full subagent round. For the
heaviest gates, two sequential rounds (fix after round 1, then a fresh subagent on the result) — that's the
v1.6→v1.14 RFC cadence that worked. Skipping the subagent on a big change is a corner-cut; launching it for a
one-liner is wasted spend.

**8. Commit the change (only once tests are green AND the review is clean).** Commit on the working branch
with a clear English message (`feat(...)`, `fix(...)`, `chore(...)`, `docs(...)`). Commit BEFORE finalizing
results, so the commit SHA can be recorded in them. Don't bypass pre-commit hooks / lint / build — if one
fails, fix it and re-test, then commit. In this repo `docs/` is tracked: the task's plan and results files
are committed together with the code (one auditable unit).

**9. Write results → `docs/results/N.M.md`.** What was implemented, the test outcomes **including failures
and surprises** (honesty is the point — a results file that only reports success is worthless), **what the
step-7 review found, what I verified/refuted and what was fixed**, deviations from the plan, **the commit SHA
from step 8**, and any follow-ups discovered.

**10. Mark the task done in `docs/roadmap.md`** (then stop). Flip the task's checkbox `[ ]` → `[x]`. Be
honest: if it ended up partial or blocked, use `[~]` or leave `[ ]` with a note rather than claiming
completion; only `[x]` when the success criteria actually hold. Then **stop** — the next task is a new cycle.

## If reality contradicts the plan, go back to step 4

At any step — verifying online, implementing, or testing — you may discover something that invalidates the
plan: a dead dependency, a wrong assumption, a missing coupling, a design that can't actually work. When that
happens, **stop and return to step 4** — update `docs/plans/N.M.md` (record what changed and why), then
resume from the revised plan. Do **not** push forward executing a plan you now know is wrong "to avoid going
back" — that's exactly how a small discrepancy becomes shipped breakage. Re-planning on new information is
the protocol working as intended, not a failure.

**Propagate the divergence to ALL affected docs, not just the task plan.** A discovery that breaks the task
plan often also contradicts something upstream — a decision in the RFC or a task/sequencing assumption in
`docs/roadmap.md`. The RFC is a frozen baseline: changing it means a **new RFC version** (v1.15, …) with the
change recorded — by the project's convention, RFC changes go through a review cycle (step-7 protocol applied
to the RFC diff). A stale RFC section or roadmap line is as dangerous as a stale plan — it will mislead the
next task just as badly. The whole documentation set — RFC, roadmap, plans, results — is one consistent
artifact; keep it consistent at every step, not only at the end.

## Surface decisions to the user — ONLY when truly blocked

**Default is DECIDE-AND-PROCEED, not ask.** This protocol is autonomous. The user has been explicit: asking
questions on every fork derails the whole process — *"процесс так не идёт вообще"*. Almost every decision —
which approach, which tool, how to scope, whether to split a task, how much to lean on the archive, whether a
surprising number changes a default — you **make yourself**, record in the plan (chosen option + rejected
alternatives + why), and keep going. A documented decision in the plan IS the checkpoint; the user reviews it
there and can course-correct, without the process stalling on a prompt.

**`AskUserQuestion` is reserved for a genuinely impassable blocker** — you literally cannot proceed correctly
without an answer only the user has. The bar is high. Examples that clear it:
- An irreversible / destructive action whose intent is ambiguous (delete data, tear down something you
  didn't create, force-push, spend real money).
- A hard external unknown you cannot resolve by reading code, docs, or running something (a credential, a
  prod endpoint, which of two real environments to touch).
- A contradiction so fundamental that *any* choice likely wastes large effort, and the options are genuinely
  balanced with no defensible default.

Everything below that bar: pick the best option (recommended-first reasoning), write it down, proceed. If a
task is secretly several tasks, **split it yourself and do the first sub-task** — announce the split in the
plan, don't ask permission for it. If the architecture/roadmap looks wrong, note it in the plan/results and
keep going with your best call; flag it in the final summary so the user sees it — but do not block on it.

When you *do* ask: one concrete question, 2–4 options, recommended first, then wait. Never ask for permission
to continue routine progress ("should I continue?", "is the plan ok?", "should I split this?").

## When a step warrants a subagent of its own

Default to a focused solo pass — most steps don't need delegation. But some steps benefit from one extra
agent when a wrong answer is expensive:

- **Step 3 (verify online)** — when the task rests on a foundational dependency, tool, or design choice, a
  single research subagent (or `WebSearch` sweep) asking the *disconfirming* questions is almost always
  cheaper than discovering the problem mid-implementation. (This guidance exists because a shallow solo
  step-3 once let an archived dependency through.)
- **Step 1** — an `Explore` subagent when the code surface is large and unfamiliar.
- **Step 7** — the one-subagent adversarial round *by design* (see above); never more than one at a time —
  if a second perspective is needed, run a second round sequentially with the first round's findings as
  "already found, don't re-report".

Don't delegate a genuinely small, local task — that's its own corner-cut (wasted spend).

## Plan file template — `docs/plans/N.M.md`

```markdown
# N.M — <название задачи>

## Задача (из roadmap)
<дословно строка задачи + ссылки §/D/E из неё + выходной критерий фазы, на который она работает>

## Собранный контекст
- **Код прочитан:** <файлы + ключевые факты/поведение, ограничивающие изменение; кодпасы пина для upstream-фактов>
- **Доки прочитаны:** <разделы RFC (§/D/E/F/G), roadmap — ключевое>
- **Проверено онлайн:** <что проверено, ответ, ссылки на источники + заметка об актуальности>

## План реализации
<пошагово: какие файлы меняются, подход, рассмотренные альтернативы и почему отклонены,
порядок, связки с последующими задачами roadmap (их НЕ делаем — только не ломаем)>

## Критерии успеха
- [ ] <объективно проверяемый результат 1>
- [ ] <…>

## План тестирования (edge-кейсы)
| # | Сценарий / edge-кейс | Как проверить | Ожидаемый результат |
|---|----------------------|---------------|---------------------|
| 1 | happy path           | <команда/шаг> | <ожидаемо> |
| 2 | <edge: пусто/нет/конкуррентно/сбой/большое/…> | … | … |

## Риски и откат
<что может сломаться, радиус поражения, как откатить>
```

## Results file template — `docs/results/N.M.md`

```markdown
# N.M — Результаты

## Статус: <готово | частично | заблокировано>

## Что реализовано
<изменённые файлы + краткое описание фактического изменения>

## Результаты тестов
| # | Сценарий | Результат (pass/fail) | Подтверждение (вывод/лог) |
|---|----------|------------------------|----------------------------|
| 1 | …        | …                      | …                          |

## Критерии успеха
- [x]/[ ] <каждый критерий из плана, отмечен честно>

## Критика/ревью (субагент, шаг 7)
<мандат субагента; его находки с severity; моя верификация каждой (подтверждена/опровергнута, по какому
кодпасу/факту); что починено; «чисто» — если ничего несущего>

## Коммит
<SHA из шага 8>

## Отклонения от плана
<что изменилось vs план и почему — или «нет»>

## Проблемы, провалы и сюрпризы
<честный разбор всего, что пошло не так, оказалось сложнее или остаётся шатким>

## Follow-ups / новые задачи
<всплывшая отдельная работа; ссылки на задачи roadmap или предложить новые — НЕ делать сейчас>
```

## Conventions

- Tasks come from `docs/roadmap.md`; plans go to `docs/plans/N.M.md`; results to `docs/results/N.M.md`
  (one file each, named by the task ID, e.g. `0.1.md`).
- **Language:** write `docs/plans/*` and `docs/results/*` in the project's documentation language — here
  **Russian** — matching the RFC and roadmap. (This skill's own prose is English; only the *produced* files
  follow the project language.)
- Dev/test happens in the canonical environment — the homelab server (`/home/sociopacific/neon-operator`),
  accessed via Claude Desktop over SSH; Claude Code runs on the server, so everything is native.
- Respect the roadmap's **strict ordering**: a task may rely only on tasks above it; if it can't proceed
  without a later one, that's a sequencing signal to surface (see above), not a license to reorder silently.
- The pinned upstream clone lives at `/home/sociopacific/neon` — upstream claims are verified there.
- Finished a task? Write the results file, flip the checkbox, and **stop**. Picking the next task is a fresh
  cycle and (usually) a fresh checkpoint with the user.
