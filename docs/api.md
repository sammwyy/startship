# Startship HTTP API — contract

## Preview two-factor enforcement

`GET /api/system/totp-impact` is a read-only snapshot for Platform Admins. Use a signed-in Platform Admin session or the trusted local admin socket; personal access tokens cannot call this endpoint. A missing or expired session returns `401`; insufficient access or a pending authenticator challenge returns `403`.

A successful response (`200`) has three nonnegative integer counts and no per-user or per-token data:

```json
{
  "users_needing_enrollment": 8,
  "tokens_newly_blocked": 5,
  "tokens_used_recently": 2
}
```

- `users_needing_enrollment`: users who have not set up an authenticator.
- `tokens_newly_blocked`: currently usable personal tokens for the API or MCP that global enforcement would newly block. Expired and revoked tokens and tokens whose owners already use an authenticator are excluded. If global enforcement is already on, this count is zero.
- `tokens_used_recently`: the subset of `tokens_newly_blocked` with recorded use in the last seven days. This is not an inventory of automation dependencies.
