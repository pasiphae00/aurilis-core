# RFC 0000: How Aurilis is designed

Status: accepted

Design decisions that outlive a pull request are written down as numbered RFCs in this
directory. The key words MUST, MUST NOT, SHOULD, SHOULD NOT and MAY are used as in RFC 2119.

1. An RFC is one Markdown file, `NNNN-short-name.md`, numbered in order of creation.
2. An RFC has a status: `draft` (under discussion), `accepted` (the code follows it, or will),
   or `superseded by NNNN`.
3. Code and its RFC MUST NOT disagree. A change that breaks a MUST changes the RFC in the
   same commit, or isn't made.
4. An RFC says what is required and why. It SHOULD NOT restate the code: when a detail lives
   better in a doc comment, it lives there.
5. A package whose behaviour an RFC governs SHOULD name the RFC in its package comment.
6. Work that is planned but not designed goes in `docs/backlog.md`, not in an RFC.

| RFC | Subject |
|---|---|
| 0001 | Architecture and the turn pipeline |
| 0002 | Models and routing |
| 0003 | Guards and untrusted text |
| 0004 | Approvals |
| 0005 | Tools and modules |
| 0006 | Store and sessions |
| 0007 | Control socket |
| 0008 | Web surface |
| 0009 | Signing in |
| 0010 | Deployment and hosting |
| 0011 | Extensions |
| 0012 | Credentials |
| 0013 | Providers and choosing a model (draft) |
| 0014 | Looking things up (draft) |
| 0015 | Standing instructions |
| 0016 | Scheduled tasks and alerts |
| 0017 | Clients on other devices (draft) |
