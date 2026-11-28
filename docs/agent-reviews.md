# Agent reviews

An agent on the sandbox can add review comments to the diff page of a checkout.
The page shows them in place, with the name of the agent, next to the comments
that you write. You then decide what to do with each comment: send it to an
agent session, send it to the GitHub pull request with [aix](aix.md) on the
laptop, edit it, or delete it.

The agent cannot send comments anywhere. The API only stores the comments on
the sandbox. The sandbox has no GitHub credentials (see
[security.md](security.md)). Only you can send comments to GitHub, from the
laptop.

The skill in `skills/webdiff-review/` tells an agent how to review and how to
use this API.

## On the diff page

- An agent comment has a bubble with the color of the branch, and the name of
  the agent first. The comments modal shows the name too.
- The page gets new comments every 10 seconds, and when the tab becomes
  visible.
- When HEAD is not the commit that the agent reviewed, the comment says
  "outdated", because its lines can be wrong.
- **✎** makes the comment your comment: it keeps the comment, with your text
  and no author.
- **✕** deletes it on the sandbox.
- **send to <agent>** sends the agent comments with your comments, and then
  deletes them. In the prompt to an agent, an agent comment has "(from <name>)"
  after its location.
- **copy GitHub command** copies an `aix review` command. Run it on the
  laptop. `aix` reads all the comments of the checkout with `/api/review/list`,
  shows them, and posts them as a pending review only after you give its code.
  GitHub gets the text only, as your review. After the post, `aix` deletes the
  posted comments, and the page shows that at its next poll.

Your comments and the comments of agents are kept for each checkout, in
`<user cache dir>/webdiff/review/<kind>-<name>.json` on the sandbox. Your
comments have no author. They are not in the browser, so all browsers show the
same comments, and `aix` can read them. An old version of the page kept your
comments in the browser: the page moves them to the sandbox when it loads.

The author of a comment is what the sandbox tells. An agent can change the
file, so the author is only information, not a proof.

## API

All requests go to the webdiff server on the sandbox, for example
`http://$(tailscale ip -4)`. Each request selects the checkout with `path` (a
directory in the checkout) or `repo` (the URL path of the diff page, for
example `/worktrees/corp-fix/`).

### `GET /api/review/diff?path=<dir>[&file=<file>]`

Returns the diff of the default diff page (all the changes, with normal
context) as text, with the line numbers that comments use:

```
# /worktrees/tailscale-review-pr-22688/ at a00b79ad…
# <oldLine> <newLine> <kind> <text>

=== ipn/ipnlocal/serve.go
  764   777   // proxyProtoVer is …
    .   778 + 	switch proxyProtoVer {
  765     . - // optionally prepending …
...
```

`.` tells that the line is not on that side. `...` separates hunks. Comments
can be only on the lines in this output.

### `POST /api/review/add`

```json
{
  "path": "/home/ubuntu/ai/wt/tailscale/review-pr-22688",
  "author": "pi",
  "head": "<sha of the commit that the agent reviewed>",
  "comments": [
    {"file": "a.go", "newLine": "12", "text": "a line of the new file"},
    {"file": "a.go", "newLine": "12-15", "text": "lines of the new file"},
    {"file": "a.go", "oldLine": "7", "text": "a removed line"},
    {"file": "a.go", "text": "the whole file"},
    {"text": "the whole change"}
  ]
}
```

- `newLine` is a line in the new file, and `oldLine` is a line in the old file.
  Use `oldLine` only for a removed line. A range is `"a-b"`. Both ends of a
  range must be in the diff.
- A comment with no lines is a file comment. A comment with no file is an
  overall comment.
- `author` is optional (the default is `agent`). It is a short name.
- `head` is optional. If it is set, HEAD must be that commit, else the request
  fails with 409.
- The request adds all the comments or none. If a comment is not valid, the
  response is 400 with `problems`, a list of `{"index", "error"}`.
- The response has `url`, the diff page, and `ids`, the ids of the new
  comments.

### `GET /api/review/list?path=<dir>`

Returns `{"repo", "head", "comments"}`. Each comment has `id`, `file`,
`oldLine`, `newLine`, `text`, `author`, `head`, `created`, and `outdated`. The
comments of the user have an empty `author`.

### `POST /api/review/delete`

`{"path": "...", "ids": ["..."]}` deletes those comments, and
`{"path": "...", "all": true}` deletes all agent comments of the checkout, but
not the comments of the user.

### `POST /api/review/save`

The diff page uses it for the comments of the user. `{"repo": "/worktrees/corp-fix",
"file": "a.go", "newLine": "12", "text": "..."}` adds a comment with no author.
`{"repo": "...", "id": "<id>", "text": "..."}` changes the text of a comment,
and makes it a comment of the user. The response has `comment`.

## Review a pull request

`POST /api/worktrees/create` with `{"repo": "<repo>", "pr": <number>}` makes a
worktree at the head of the pull request (see [worktrees.md](worktrees.md)).
That works also for pull requests from forks. Then an agent can review the
worktree, and you can send the comments to the pull request with `aix review`.
