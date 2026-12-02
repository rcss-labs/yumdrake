# Set up SSO and group mappings

Yumdrake signs people in with SAML 2.0. People sign in through your identity provider, are created in Yumdrake on first sign-in, and get their groups from what the identity provider says. Password sign-in for local users stays available next to SSO.

Only a **global admin** can change the SSO settings, because whoever controls the identity provider can sign in as anyone. A holder of `manage_access` who is not an admin can read the settings and check them, but not change them.

## Give the identity provider these values

Take them from **Admin, Single sign-on**, or build them from your public URL (`YUMDRAKE_PUBLIC_URL`):

| Value | Address |
| --- | --- |
| Service-provider metadata | `<public URL>/saml/metadata` |
| Assertion consumer service (HTTP-POST binding) | `<public URL>/saml/acs` |
| Entity ID | `<public URL>/saml/metadata` by default; you can set another |

## Configure Yumdrake

1. Open **Admin, Single sign-on**.
2. Paste the identity provider's **metadata XML**. Yumdrake does not fetch it from a URL. The metadata needs a signing certificate and an HTTP-Redirect or HTTP-POST sign-on endpoint.
3. Optionally set the **service provider entity ID**, and the attribute names:
   - **Groups attribute**: the attribute that carries the person's groups. Default `groups`.
   - **Email attribute**: leave empty to use the NameID as the email.
   - **Name attribute**: the display name. Default `displayName`.
4. Switch **Single sign-on enabled** on and save.
5. Use **Test** to check the stored metadata. It reports the identity provider's entity ID and the sign-in address it found, without signing anyone in.

Leaving the metadata box empty on a later save keeps the stored metadata. When SSO is on, the sign-in page offers it next to the password form.

## What the identity provider must do

- Sign the response or the assertion with **SHA-256 or stronger**. SHA-1 signatures are refused.
- Do **not** encrypt assertions. Encrypted assertions are not supported.
- Only sign-ins **started from Yumdrake** are accepted. A sign-in started at the identity provider ("IdP-initiated") is refused.

Yumdrake generates its own signing key and certificate on first use and stores them encrypted.

## Map identity-provider groups to Yumdrake groups

1. [Create the Yumdrake groups](manage-users-groups-and-permissions.md) and give them grants.
2. Open **Admin, Groups and permissions** and find **Identity provider group mappings**.
3. Add a mapping: the identity-provider group name (up to 255 characters) and the Yumdrake group.

How mappings are applied:

- At every SSO sign-in, a person's memberships that come from the identity provider are **replaced** by what the mappings say for the groups in that sign-in.
- An identity-provider group with no mapping is created as a Yumdrake group of the same name, with no permissions, and mapped automatically. A new group gives no access until an admin [adds grants](manage-users-groups-and-permissions.md) to it.
- A name that already exists as a Yumdrake group (ignoring case) is **not** mapped automatically, so a group at the identity provider cannot pick up permissions by sharing a name. Map it by hand if you want it.
- Names that are not valid Yumdrake group names (empty, over 100 characters, or with control characters) are ignored. Automatically created groups are never admin groups.
- Memberships an admin added by hand are kept.
- A session lasts at most 24 hours, so a person removed from a group at the identity provider loses it a day later at the latest. Their CLI tokens stop working when the last SSO sign-in is older than `YUMDRAKE_TOKEN_SSO_MAX_AGE` (168 hours by default); they then need to run `yumdrake login` again.
- Only a global admin may map a group to an **admin** group.

A person who signs in with SSO and has no mapped group can only view.

## Keep a break-glass admin

Keep the local admin from `create-admin` (see [Installation](../installation.md#4-create-the-first-admin)). If the identity provider is down or misconfigured, that account is how you get in and fix it. See [Security](../security.md#the-break-glass-account).

## What can go wrong

| Symptom | Cause |
| --- | --- |
| Saving fails: "no signing certificate" | The metadata is missing the identity provider's signing certificate. |
| Sign-in fails after the identity provider | The response is not signed with SHA-256 or better, the assertion is encrypted, or the sign-in was started at the identity provider. Look for `saml.rejected` entries in the audit log. |
| Everyone lands without permissions | No mapping for their groups, or the groups attribute has another name than the one set here. |
| `YUMDRAKE_PUBLIC_URL` was changed | The ACS URL and entity ID changed with it; update the identity provider. |
