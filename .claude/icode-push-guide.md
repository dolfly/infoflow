# iCode Review Handoff Guide

## Repository lane

- Remote: `ssh://wangyi71@icode.baidu.com:8235/baidu/baidu-hi/infoflow-go-sdk`
- Base branch: `master`
- Canonical integration branch: `integration/sdk`
- Review ref: `refs/for/integration/sdk`

The release coordinator creates `integration/sdk` from the approved delivery
commit when the branch is absent. After all required local and real-service
gates pass, the agent may push a reviewed commit range only to
`refs/for/integration/sdk`.

## Required gates and review push

Before review handoff, create or reuse the independent Go SDK iCafe card,
record it in the control-plane `cards.json`, and put its `so-comm-<number>` ID
at the start of every commit subject in the reviewed range. Every reviewed
commit must also contain a Gerrit `Change-Id`.

From the control-plane repository, run the configured readiness and card gates
before creating the target branch or pushing the review ref:

```bash
tools/check-remote-branch-ready.sh <change-id> go integration/sdk
tools/check-card-push-ready.js <change-id> --language go --branch integration/sdk
tools/sync-icafe-cards.js <change-id>
icode-cli api create_branch --repo baidu/baidu-hi/infoflow-go-sdk --branch integration/sdk --from <approved-delivery-commit>
git push origin HEAD:refs/for/integration/sdk
```

The target branch creation command is needed only when `integration/sdk` does
not already exist. The release coordinator must use the delivery commit
recorded by the current change instead of inferring it from `master`.

## Prohibited operations

- Do not push directly to `refs/heads/*`.
- Do not target `master`, `main`, `refs/for/master`, or `refs/for/main`.
- Do not merge the iCode review, move iCafe workflow state, publish a package,
  create a tag, or write formal release notes as an agent action.

The review push is only an auditable handoff. Human owners review and merge the
iCode change, transition iCafe state, publish packages, and create tags.
