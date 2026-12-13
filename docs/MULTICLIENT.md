# Running multiple MCP clients

Existing /mcp/<legacy-key> URLs still work. All holders of that URL share the
single legacy identity. For separate ownership, configure each client with a
different URL and a different stable ID using the optional -clients file. This
is a launch-time option; this change does not alter an existing deployment.

The file is operator-managed, preferably outside all exposed workspaces and
readable only by the operator/service account. It contains SHA-256 verifiers,
not bearer tokens. Its JSON shape is:

    {
      "clients": [
        { "id": "dot", "token_sha256": "<64 hexadecimal characters>" },
        { "id": "gemini", "token_sha256": "<64 hexadecimal characters>" }
      ]
    }

These are placeholders, not valid verifier values. A named bearer token must
be a canonical unpadded base64url encoding of 32 cryptographically random
bytes. Hash the exact textual token and put only that digest in the file. Give
the client its own /mcp/<named-token> URL privately. IDs are lowercase,
match [a-z][a-z0-9_-]{0,47}, and cannot be legacy or operator. IDs and digests
must be unique; do not recycle a stable ID for a different owner.

The server checks the current file on every named-key request. Replace it
atomically when updating it. Removing a mapping revokes that client's
subsequent requests, without restarting or revoking other clients. Replacing a
digest at the same ID preserves that ID's job visibility. Missing, malformed
or oversized files reject named keys; they do not disable the legacy key.
A client that still holds the shared legacy URL can still act as legacy.
Revocation does not interrupt requests or jobs already accepted; use the
operator controls to cancel those explicitly.

Clients list, query, input to, and cancel only their own jobs. The local
operator console retains an all-jobs view. The running-job capacity is still
shared. Idle clients have no connection/session to display as "online";
authenticated initialize, tool calls and job events record activity in
audit.jsonl. Use client_id and server request_id to correlate requests and job_id
to link startup and exit. The job_finished status and exit_code describe the
process; tool_finished OK only describes the MCP handler. Control denials do
not record the other client's job details. MCP request arguments, prompts,
stdin, bearer tokens and output are not copied into these records. The
separate media-download event is unchanged. The runtime log reports audit
write failures; a partial audit log is not proof an action did not occur.

For incremental job output, preserve the stdout and stderr offsets separately.
A completed process can still have pages to read: keep polling until
output_complete is true. The service retains a finished job's output for at
least two minutes while this process remains running, then reclaims old
completions under count pressure. A recent expired job reports job_expired to
its owner. Output retention is not across service restart. New starts may
return jobs_busy or jobs_retention_full rather than evict unread fresh output.

This separates MCP identities and prevents accidental cross-client job
control; it is not an OS sandbox. A caller with shell access can still run
with the service account's OS permissions. Use separate worktrees for different
writers and separate OS accounts or servers for mutually untrusted clients.

## Workspace changes and rollback

The workspace selected by a file tool is the scope of its paths, including
absolute paths. A more specific configured root is a separate workspace,
even if its directory sits under another configured root. Select it
explicitly. This still does not grant separate per-client workspace ACLs.

New snapshots belong to the caller that created them. Older snapshots without
an owner remain with legacy. Existing file edits are rechecked before
replacement, but an external editor or unrestricted shell is not serialized
by the patch lock. A batch is not a filesystem-wide atomic transaction.
If a write fails, only paths confirmed written by that patch are compensated,
and compensation leaves a later file version alone. Inspect a
recovery_required result and the saved snapshot before taking further action.
