# creditflow.example

## Agent Instructions

This microservice implements agentic workflows. See `.claude/rules/workflows.txt` for the conventions.

## Overview

The creditflow example implements a multi-step credit approval workflow that exercises the core workflow features:
fan-out/fan-in, forEach with a reducer, a subgraph run from a task, goto loops, error transitions, and time budgets.

## Workflows

### CreditApproval

The main workflow. Accepts an `Applicant` and produces `approved`, along with the `creditVerified`,
`employmentFailures`, and `identityVerified` results it was decided from.

```
SubmitCreditApplication -> (fan-out)
  |- VerifyCredit ----------------------------> ReviewJoin
  |    `- (on err) HandleCreditError ---------> ReviewJoin
  |- VerifyEmployment (forEach employer) -----> ReviewJoin
  `- RunIdentityVerification (flow.Subgraph) -> ReviewJoin
                                                   |
                                ReviewJoin -> ReviewCredit -> Decision -> END
                                         \       ^   |
                                   (goto) v      |   v (goto)
                                        RequestMoreInfo
```

- `SubmitCreditApplication` unpacks the applicant into individual state fields. It gives an applicant without employers one
  without a name, which `VerifyEmployment` fails: a forEach over an empty list runs no branch, so the applicant would pass
- `VerifyCredit` checks credit score >= 550. On error, routes to `HandleCreditError`
- `HandleCreditError` receives the `TracedError` via `onErr`, sets `creditVerified = false`
- `VerifyEmployment` runs once per employer via forEach; failures summed with `ReducerAdd`
- `RunIdentityVerification` calls `flow.Subgraph` to run the `IdentityVerification` child workflow (see below) and
  adopts its `identityVerified` output
- `ReviewJoin` and `ReviewCredit` are two graph nodes sharing the `ReviewCredit` task. `ReviewJoin` is the fan-in
  that closes the fan-out; `ReviewCredit` is where `RequestMoreInfo` loops back to. The split exists because a fan-in
  needs a cohort to close and a re-entry from the loop has none, so the loop target cannot be the fan-in. llm.core's
  `ChatLoop` splits `FirstLLM`/`NextLLM` for the same reason.
- The review rejects credit that was not verified, whether the score is below 550 or `VerifyCredit` failed, so that the
  error route holds at any score. It approves scores of 580 and up, and uses goto to `RequestMoreInfo` for very borderline
  ones (550-579) until two attempts are made and then approves
- `Decision` ANDs all verification results

### IdentityVerification (subgraph)

```
InitIdentityVerification -> (fan-out)
  |- VerifySSN
  |- VerifyAddress
  `- VerifyPhoneNumber (1s time budget)
       | (fan-in)
       v
  IdentityDecision -> END
```

## The demo page runs the workflow itself

`Demo` creates the flow and waits for it, which a microservice that provides a workflow normally leaves to its callers. Here
the page is the trigger, submitted by a person, and the flow never parks, so it ends well within the request. A page for a
flow that can outlast its request returns the flow key and polls instead, as that of `banksupport.example` does. The page
has no `requiredClaims`, so that the tour can open it in a browser.

The history that the page shows has no data, so the page loads what each step changed with the foreman's `Step`, one call for
each step, in parallel.

A failure to run the workflow is returned as an error rather than shown in the page, so that the HTTP ingress decides how
much of it a client may see.

## Why no fault injection

creditflow deliberately has no fault-injection hooks (no `faultInjection`-style field that tasks inspect to force error/retry/sleep/interrupt/timeout/goto behaviors). Those workflow mechanisms are stress-tested in isolation by the dwarf workflow engine's own test suite, so this example stays a clean illustration of a *real* workflow shape, without test-only branches.
