# Change or reset a password

Only `local` users have a Yumdrake password. Users who sign in through SSO and `service` accounts do not. This page covers the four cases: changing your own password, resetting someone else's, the break-glass admin from the host, and SAML users.

## Change your own password

1. Click your name in the sidebar. It opens your profile.
2. Under **Change password**, enter your current password and the new one.
3. Choose **Change password**.

The new password must be at least 12 characters, and it must differ from the current one. When it is saved, every other session of yours ends. Your current session and your CLI tokens stay as they are. A reset link made for you earlier stops working.

If the current password is wrong, nothing changes. Wrong attempts count toward the sign-in limits, the same as a failed sign-in. See [Security](../security.md).

## Reset another user's password

Use this when someone has forgotten their password. You need `manage_access`.

1. Open **Admin, Users** and find the user.
2. Choose **Create reset link**.
3. Copy the link with **Copy link**. It is shown once, with the time it expires.
4. Send the link to the person by a channel you trust.

The person opens the link, enters a new password and chooses **Set password**. They are not signed in afterwards; they sign in with the new password.

Some rules:

- The link works once, and for 24 hours. A newer link for the same user replaces the older one.
- The link carries its secret after the `#`, so it is not sent to the server when the page opens. Yumdrake stores only a hash of it.
- Using the link ends every session of that user. CLI tokens are kept.
- The link is checked again when it is used. It stops working if the person who made it is disabled or can no longer reset that user, for example because the user has since joined an administrator group. The person then sees the same "invalid, used or expired" message, and you make a new link. A link made from the command line is not checked this way.
- If the user changes their own password first, a pending link stops working.
- You cannot make a link for your own account. Use the profile form for that.
- You cannot make a link for an SSO user or a service account, or for a disabled user. Enable the user first.
- A non-admin cannot reset an administrator, or a user in a group wider than their own. The same rule applies as for disabling a user.

## Break-glass from the command line

Use this when nobody who can reset passwords can sign in, for example when the break-glass admin has forgotten their password. You need a shell on the host with the orchestrator's environment.

```sh
docker compose exec -T orchestrator /yumdrake-orchestrator reset-password --email admin@example.com
```

It prints the link and its expiry:

```text
reset link: https://yumdrake.example.com/reset-password#...
expires: 2026-11-30T09:00:00Z
```

Open the link in a browser and set the new password. The command needs `YUMDRAKE_PUBLIC_URL` to build the link; without it, the command exits with code `2` and names the variable. It also exits `1` for an unknown email, or for a user who cannot be given a link. The link is audited as `user.password_reset_create` with no actor, so the audit log shows that it came from the host.

Keep the printed link out of shell history and out of logs. See [Operations](../operations.md).

## SAML users

A user who signs in through SSO has no Yumdrake password, so neither change nor reset applies:

- The profile page does not show the change form to a SAML user. A direct request is refused with `400` "your password is managed by your identity provider".
- An administrator cannot create a reset link for a SAML user. The page and the API answer "this user signs in through the identity provider; their password is managed there".

Change the password at your identity provider. For a user who must sign in without it, keep a `local` break-glass admin; see [Security](../security.md#the-break-glass-account).
