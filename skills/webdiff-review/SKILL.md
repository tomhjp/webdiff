---
name: webdiff-review
description: Review code changes (a GitHub pull request, a branch, or your own work) and put the review comments in context on the webdiff diff page, where the user reads them and decides which to send. Covers how to set up a checkout of a PR, how to do a good review, and the webdiff review API. Use when asked to review a PR or a diff, or to leave review comments in webdiff. Never posts to GitHub.
---

# Review changes and comment on webdiff

You review a change and add your comments to the webdiff diff page of the
checkout. The user reads them there, next to the code. The user then sends,
edits, or deletes each comment. Your comments can go to GitHub as the review
of the user, or to the agent that wrote the code. The user decides.

## Rules

1. **Never post to GitHub.** Do not run `gh pr review`, `gh pr comment`,
   `gh api` with POST, PATCH, or DELETE, or anything else that writes to
   GitHub. Do not push. The webdiff API is the only place for your comments.
   (The sandbox has no GitHub credentials, and `gh` on the sandbox is a
   read-only copy of GitHub data. Thus a write fails. Do not try other ways.)
2. **Do not change the checkout that you review.** Do not commit, amend,
   rebase, or edit files in it. You can run builds and tests. If a test makes
   files, delete them after.
3. **Comments are for the author of the change.** Notes for the user (what you
   ran, what you are not sure about, how much time it took) go in your reply
   to the user, not in a comment.
4. **Write each comment so that the user can send it as their own.** Do not
   say that you are an AI or an agent. Do not refer to this conversation.

## 1. Get the checkout

The webdiff agent API is on a Unix socket on this host,
`~/.cache/webdiff/agent.sock`. Each request below uses it with
`curl --unix-socket ~/.cache/webdiff/agent.sock http://agent/api/...`. The
host name `agent` is only a placeholder; curl connects to the socket.

- **Your own work, or a branch that is checked out:** use the checkout that
  you are in. It must be a repo in `~/ai` or a worktree in `~/ai/wt`.
- **A GitHub pull request:** make a worktree at the head of the PR. This works
  also for a PR from a fork:

  ```sh
  curl -sS --fail-with-body --unix-socket ~/.cache/webdiff/agent.sock \
    -X POST http://agent/api/worktrees/create \
    -H 'Content-Type: application/json' \
    -d '{"repo":"tailscale","pr":22688}'
  # {"path":"/home/ubuntu/ai/wt/tailscale/review-pr-22688","url":"https://<wdd>/worktrees/tailscale-review-pr-22688/"}
  ```

  `repo` is the directory name in `~/ai`. Work in `path`. If the worktree is
  there already, the response is the same. To get new commits of the PR:

  ```sh
  git fetch <remote> +refs/pull/<n>/head:refs/webdiff/pull/<n>
  git reset --hard refs/webdiff/pull/<n>
  ```

  `<remote>` is the remote of the checkout (`git remote`), for example `ro` or
  `origin`.

Record HEAD. You send it with the comments, so that they agree with the code
that you reviewed:

```sh
HEAD_SHA=$(git rev-parse HEAD)
```

## 2. Understand the change

Do not comment before you understand what the change must do and how it does
it.

1. **Read the intent.** For a PR, read the description and the linked issues:
   `gh pr view <n> --repo <owner>/<repo>` and `gh issue view <n> --repo ...`.
   Read the commit messages: `git log --format='%h %s%n%n%b' <base>..HEAD`.
2. **Read the diff with the line numbers of webdiff.** This is the diff that
   the diff page shows. Comments can be only on its lines:

   ```sh
   curl -sS --unix-socket ~/.cache/webdiff/agent.sock "http://agent/api/review/diff?path=$PWD"
   curl -sS --unix-socket ~/.cache/webdiff/agent.sock "http://agent/api/review/diff?path=$PWD&file=ipn/ipnlocal/serve.go"
   ```

   Each line is `<oldLine> <newLine> <kind> <text>`. `.` tells that the line
   is not on that side. `...` separates hunks.
3. **Read more than the diff.** Read all of each changed function, its callers
   (`rg`), and its tests. Many bugs are in the code that did not change: a
   caller that now gets a new error, a second copy of the logic, a lock that
   the new code does not hold.
4. **Read the rules of the repo.** Read `AGENTS.md`, `CLAUDE.md`,
   `CONTRIBUTING.md`, and the style guides of the repo, if they exist. Comment
   against these rules, not against your own taste.
5. **Run it.** Build and vet the changed packages, and run their tests. If you
   think that there is a bug, try to show it: write a small test or a small
   program, and run it. Then delete it. A comment that says "this fails when X,
   I tried it" is much better than "this can fail".

## 3. What to look for

In this order. Spend your time at the top of the list.

1. **Correctness.** Does the code do what the description says? Edge cases:
   empty, nil, zero, the maximum, unicode, a closed connection, a cancelled
   context, a retry, a restart. Off-by-one errors. Errors that are ignored or
   lost. Wrong behavior when the input is not trusted.
2. **Security.** Input from users or from the network, paths, shell commands,
   SQL, HTML, secrets in logs or errors, authorization checks, data races that
   an attacker can control.
3. **Concurrency and resources.** Locks, goroutines that never stop, channels,
   shared maps, timeouts, files and connections that are not closed, memory
   that grows with no limit.
4. **Compatibility.** Changes to APIs, wire formats, config, flags, stored
   data, and behavior that callers depend on. Migrations and rollbacks.
5. **Tests.** Do the tests examine the new behavior and the edge cases? Would
   they fail if the fix were removed? Are they flaky (sleeps, real time, real
   network, order)?
6. **Design.** Is there a simpler way? Is the logic in the correct place? Does
   it copy code that is already in the repo?
7. **Readability.** Names, comments that are wrong or missing, dead code.
   Comment on these only when they make the code hard to understand or to
   change.

Do not comment on things that a formatter or linter finds, unless the repo has
no such tool. Do not ask for changes that are only your preference.

## 4. Write good comments

- **One issue in each comment.** Put the comment on the most specific line or
  range. If the same issue is in many places, write one comment at the first
  place, and list the other places in it.
- **Start with the kind of comment**, so that the author knows what to do:
  - `Bug:` the code is wrong. Tell how it fails.
  - `Security:` the code is not safe.
  - `Question:` you do not know if it is wrong. Ask. Do not claim.
  - `Suggestion:` a better way, but the code is not wrong.
  - `Nit:` small, and the author can ignore it.
- **Tell what, why, and what to do.** "Bug: if `ctx` is cancelled while
  `lockAndWait` waits, `mu` stays locked, and the next call hangs. Unlock in a
  defer, or check `ctx.Err()` after the wait." Give the evidence: the input
  that fails, the test that you ran, the caller that breaks.
- **Be short and specific.** Do not repeat the code back. Do not explain what
  the author obviously knows.
- **Be kind.** The author can be a contributor from outside the company. Write
  about the code, not about the person.
- **Fewer, better comments.** Five comments that matter are better than
  twenty that do not. If you find no problems, say that in the overall
  comment. Do not invent problems.
- **Code suggestions.** To give replacement code for the lines of a comment
  on the new side, use a GitHub suggestion block. It must replace all the
  lines of the comment, and only them:

  ````
  Suggestion: return the error, so that the caller can retry.
  ```suggestion
  	return fmt.Errorf("format PROXY header: %w", err)
  ```
  ````

- **One overall comment** (no file), at most. In two to five sentences: what
  the change does, your conclusion (ready, ready after small changes, or needs
  more work), and the most important problems. The user can send it as the
  body of the review.

## 5. Post the comments

Write the comments to a JSON file, then post them with `jq` and `curl`:

```sh
cat > /tmp/review-comments.json <<'EOF'
[
  {"file": "ipn/ipnlocal/serve.go", "newLine": "778-783", "text": "Question: ..."},
  {"file": "ipn/ipnlocal/serve.go", "oldLine": "827", "text": "Bug: ..."},
  {"file": "ipn/ipnlocal/serve_test.go", "text": "Suggestion: ..."},
  {"text": "This change ... Ready after the small changes below."}
]
EOF
jq -n --arg path "$PWD" --arg head "$HEAD_SHA" --arg author pi \
  --slurpfile c /tmp/review-comments.json \
  '{path: $path, head: $head, author: $author, comments: $c[0]}' |
curl -sS --fail-with-body --unix-socket ~/.cache/webdiff/agent.sock \
  -X POST http://agent/api/review/add \
  -H 'Content-Type: application/json' --data @-
```

- `newLine` is the line number in the new file (the second number of
  `/api/review/diff`). Use it for added lines and for context lines.
- `oldLine` is the line number in the old file (the first number). Use it only
  for removed lines (kind `-`).
- A range is `"a-b"`. Both ends must be lines of the diff, on the same side.
- No lines: a file comment. No file: the overall comment. For unchanged code
  outside the diff, use a file comment that names the line, for example
  "`foo.go:120`: ...".
- `author` is your name in lowercase, for example `pi` or `claude`.
- The request adds all the comments or none. If the response is 400, read
  `problems` (each has the `index` of a comment and the `error`), correct the
  comments, and post all of them again. If it is 409, HEAD changed: look at the
  new commits, and review again.

Make sure that the comments are there:

```sh
curl -sS --unix-socket ~/.cache/webdiff/agent.sock "http://agent/api/review/list?path=$PWD" |
  jq '.comments[] | {id, author, file, newLine, oldLine, outdated}'
```

## 6. Review again

When the change gets new commits or new working-tree edits, list your
comments first. Do not add the same comment again. Delete your comments that
are addressed or no longer correct, by id. Do this also when you make the
changes yourself (for example, when the user tells you to implement your
review comments). A comment that is addressed stays on the page until you
delete it, and the user must not have to sort out which comments still apply.
Delete only the comments that have your `author`:

```sh
curl -sS --fail-with-body --unix-socket ~/.cache/webdiff/agent.sock \
  -X POST http://agent/api/review/delete \
  -H 'Content-Type: application/json' \
  -d '{"path":"'"$PWD"'","ids":["<id>","<id>"]}'
```

The list API shows only the comments on the sandbox: those of agents. The
comments of the user are not on the sandbox, and you do not see them. A
comment with no `author` or the author `unknown` is not yours: do not delete
it.

## 7. Tell the user

Reply with:

- The URL of the diff page (`url` in the response of `/api/review/add`).
- The number of comments, and the one to three most important problems.
- What you ran (build, tests, a reproduction), and what you did not examine.

Remind the user that the comments are only on webdiff. To send them to GitHub,
the user runs `aix review <owner/name> <path>` on the laptop.
