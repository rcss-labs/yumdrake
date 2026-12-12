# Rotate secrets and tokens

What you can rotate, and how, depends on the secret. This page lists each one and says plainly where this version of Yumdrake has no replace operation.

| Secret | Where it lives | Rotate by |
| --- | --- | --- |
| CLI token of a person | The person's machine; a hash on the server | [Revoke and create a new one](#cli-tokens) |
| Service account token | The pipeline's secret store; a hash on the server | [Mint a new one, then revoke the old](#service-account-tokens) |
| Slack bot token | Encrypted in the database | [Store a new one](#slack-token) |
| Local user password | A hash in the database | [Change it, or send a reset link](#passwords) |
| Valkey password | `.env`, or your secrets service | [Change it and restart](#database-and-valkey-passwords) |
| PostgreSQL password | `.env`, or Secrets Manager | [Change it and restart](#database-and-valkey-passwords) |
| The local secret keys (`YUMDRAKE_LOCAL_SECRET_KEY` and two more) | `.env` | [Do not change it](#the-local-secret-key) |
| AWS credentials of the hosts | Instance role, or `.env` | [Rotate outside Yumdrake](#aws-credentials) |
| AWS credentials and GitHub tokens stored in Yumdrake | Encrypted in the database | [Edit the connection](#credentials-stored-in-yumdrake) |
| Secrets job steps use (Admin, Secrets) | AWS Secrets Manager | [Change it in AWS, then Mark rotated](manage-secrets.md#rotation-dates-and-owners) |
| SAML signing key | Encrypted in the database | Generated on first use; there is no rotation operation |

## CLI tokens

Tokens look like `ymd_...`. They are shown once, stored only as a SHA-256 hash, expire (90 days by default, at most 365) and can be revoked.

1. Create the new token: run `yumdrake login` on the machine, with `--profile NAME` for a profile that is not the current one (it saves the new token in that profile but does not revoke the old one), or create a token on the **CLI** page of the web application.
2. Revoke the old one on the **CLI** page, or run `yumdrake logout` on the machine that holds it. `logout` revokes the selected profile's token on the server and removes it from the config file. `yumdrake configure remove NAME` does the same and deletes the profile too.
3. Creating and revoking tokens needs a browser session: a token cannot renew itself. A token can only revoke itself, even when it is read-only.
4. When you create the new token, choose what it may do: **limited** to the permissions you pick (the default; with none it can only view), or **full access** (it acts as you), and whether it is **read-only**. Give a token only what the machine needs. You can change this later on the same page without replacing the token; the change applies to its next request. A token made before token permissions existed is full access until you edit it.

To revoke someone else's token (a leaked token, a colleague who left), an administrator with `manage_access` opens **Admin, CLI tokens**. It lists every token that is not revoked with its owner, when it was last used and when it expires; search by owner or token name and press **Revoke**. The token stops working at once and the audit log records `token.revoke` with the owner. A token cannot do this: it needs a browser session.

A person's tokens are revoked at once when the person is **disabled**; enabling them again does not bring the tokens back. A token of a SAML user also stops working when their last SSO sign-in is older than `YUMDRAKE_TOKEN_SSO_MAX_AGE` (168 hours by default); they run `yumdrake login` again.

## Service account tokens

1. A global admin mints a new token for the service user ([Manage users, groups and permissions](manage-users-groups-and-permissions.md#a-token-for-a-service-account)). Choose a lifetime (the default is 90 days) and what the token may do. A new token is limited, so pick the permissions the pipeline needs, or choose full access.
2. Put the new token in the pipeline's secret store and run the pipeline once.
3. Revoke the old token. Disabling the service user revokes every token it has, which is the right move if a token leaked.

The audit log records the minting with the token's id and name, never its value.

## Slack token

**Admin, Slack**: paste the new bot token and save. It replaces the old one. If Slack revoked the old token, the page shows it as invalid until you do this.

## Passwords

A local user changes their own password on their profile page, and an administrator can send a one-time reset link. See [Change or reset a password](change-or-reset-a-password.md). For the break-glass admin, run `reset-password` on the host. `unlock` only clears the failed-sign-in counter; it does not change a password.

## Database and Valkey passwords

With Compose, change `YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD` or `YUMDRAKE_RUNNER_VALKEY_PASSWORD` in `.env`. Valkey takes its users and passwords from the environment at start, so recreate the services:

```sh
docker compose up -d --force-recreate
```

The two service database roles, `yumdrake_orchestrator` and `yumdrake_runner`, take their passwords from `YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD` and `YUMDRAKE_RUNNER_DATABASE_PASSWORD`: change them in `.env` and run `docker compose up -d --force-recreate`, which runs the `migrate` service again and sets the new passwords on the roles.

The owner's password, `YUMDRAKE_DATABASE_PASSWORD`, is set in the data directory when PostgreSQL is first created. Changing `.env` alone does not change it: change it in the database too, for example `ALTER USER yumdrake PASSWORD '...'` from `docker compose exec postgres psql`, and then update `.env` and recreate the services.

On ECS the owner's password is generated by RDS and kept in Secrets Manager; rotate it there. The service passwords are Secrets Manager secrets made by the Terraform example; run the migrate task after changing them, so the roles get the new passwords.

## The local secret key

`YUMDRAKE_LOCAL_SECRET_KEY`, `YUMDRAKE_LOCAL_SHARED_SECRET_KEY` and `YUMDRAKE_LOCAL_RUNNER_SECRET_KEY` encrypt stored connections, config copies and log archives (the runner's key also opens AWS deployment credentials, which are sealed to the public key `YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY`). **There is no re-encryption operation.** Changing a key makes everything encrypted under the old key unreadable: stored GitHub and AWS credentials, the Slack token, the SAML keys, config copies and archived logs. Keep the same keys for the life of the installation, and keep a copy apart from the data.

On ECS, with `YUMDRAKE_SECRETS_MODE=kms`, the key is an AWS KMS key. Use KMS's own key rotation, which keeps decrypting data written under earlier key material.

## AWS credentials

- **Instance role or task roles**: nothing long-lived is stored. Rotation is AWS's.
- **Access keys in `.env`** (the Compose option with one IAM user per service): create a new key for the IAM user, put it in `.env`, run `docker compose up -d`, then delete the old key in IAM.

## Credentials stored in Yumdrake

To rotate a stored secret, edit its connection and press **Replace** on the secret. The new value is encrypted and the old one is overwritten; it can never be read back. Keep the old credential working until the new one is saved and tested, then revoke it at its provider.

- **AWS access key** (**Admin, AWS accounts**): in IAM, create a new access key for the user. Edit the account and enter the new key ID; the secret field then opens. Enter the new secret and save. Test the account, then delete the old key in IAM.
- **GitHub token** (**Admin, GitHub**): create a new token. Edit the connection, press **Replace** on the access token, enter the new token, and save. Then revoke the old token.
- **GitHub App private key**: generate a new private key for the App. Edit the connection, press **Replace** on the private key, and save. Then delete the old key in the App settings. A changed App ID always needs its private key too.

A role has no secret to rotate: Yumdrake stores only its ARN and external ID. Edit the account to change either. The owner of a GitHub connection and the AWS account ID cannot change; create a new connection for those.

After a save, the orchestrator and runners use the new credentials as described in [Operations](../operations.md#editing-connections).

## Secrets job steps use

The value of a secret that a job step uses lives in AWS Secrets Manager. Yumdrake holds only the reference (its name and ARN), so there is no replace operation here.

1. Change the value in Secrets Manager.
2. In Yumdrake, open **Secrets** and press **Mark rotated** on the entry. This needs `manage_secrets`. It sets **Value changed** to now.

Yumdrake cannot see the change made in AWS, so this step is what records it. The rotate-by date and the owner are set on the same entry; see [Rotation dates and owners](manage-secrets.md#rotation-dates-and-owners).
