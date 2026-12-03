---
name: heron
description: Check on or act on the user's open GitLab merge requests through the running heron dashboard. Use when the user asks what needs them, how their MRs are doing, about a pipeline, approvals, threads or review bot scores, or asks to refresh, merge or get a bot review on an MR, especially from their phone over Remote Control.
---

# heron

The user keeps `heron` running in a terminal. It polls GitLab and answers on a local socket. Drive it with these commands; don't call the GitLab API yourself for anything they cover.

| Command | Use it to |
| --- | --- |
| `heron status` | list open MRs that aren't drafts, most urgent first, then the review queue: other people's MRs to review or back to the user after new commits or replies |
| `heron status --json` | get full detail: threads (author, file, text), approvers, review bot scores, JS size, agent runs, recent events, Claude profile status |
| `heron refresh` | fetch from GitLab now instead of waiting for the next poll |
| `heron merge <ref> --yes` | merge an MR GitLab reports as ready; `<ref>` is `38053`, `!38053` or `project!38053` |
| `heron revert <ref> --yes` | open an MR that reverts one of the user's merged MRs (never merges it); `heron status` lists merged MRs that are failing, rolling out or live |
| `heron review <ref>` | ask the configured review bots (Greptile, CodeRabbit…) to review an MR again (posts a comment mentioning each) |

If a command says the dashboard isn't running, tell the user to start `heron` in a terminal. `heron status` still prints the last saved snapshot then; say how old it is.

## Answering

The user is often on a phone. Lead with what needs them: failing pipelines, rebases, open threads, agent runs waiting for review, and MRs ready to merge. One line per MR, using its `!iid` and a short title. Skip drafts unless asked.

## Acting on GitLab

Merging can't be undone, and a review request posts a comment others see. Before running `heron merge`, `heron review` or `heron revert`, name the MR (`project!iid` and title) and, for a merge, its target branch, and get an explicit yes in this conversation for that specific MR. A general "merge whatever's ready" still needs you to list the MRs and get a yes. `heron` refuses to merge anything GitLab doesn't report as mergeable and pins the merge to the commit it last saw, so if it refuses, report why rather than retrying.
