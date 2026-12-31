---
title: Suppressions
description: How the per-app suppression list works, what adds an address to it automatically, and how spam-complaint feedback loops feed it.
---

# Suppressions

Each app has one **suppression list**: addresses Thinpost will not send to for that app. It protects your reputation by honoring bounces, complaints and unsubscribes without your code having to.

## How the list behaves

- Addresses are lowercased, and matching is case-insensitive on the whole address. Unicode and punycode forms of an internationalized address do not match each other.
- The check runs **per SMTP attempt**, when the delivery is claimed, against the current list. A suppression added while an attempt is in flight does not stop it, and it is not retroactive for mail already sent.
- A suppressed recipient's delivery fails with the local outcome `suppressed` and **no SMTP attempt**. If every recipient of a message is suppressed, the message's status is `suppressed`. A partly suppressed message is accepted and the suppressed recipients drop out.
- Suppressed recipients still count toward the app's daily recipient limit, which is charged when the message is accepted.
- Removing an entry does not resend deliveries already dropped. Your app must resubmit.
- Cc and Bcc recipients are checked like To recipients.

Entries are stored in plaintext in PostgreSQL, so they appear in database backups. No address is logged, audited or put in a URL.

## Where entries come from

Each entry has a **reason** and an **origin**.

| Reason | Added when | Origin |
| --- | --- | --- |
| `hard_bounce` | A recipient's server rejects `RCPT TO` permanently in a way that says the mailbox does not exist or cannot receive (see below). Added in the same transaction that records the result. Some entries expire after 30 days. | `recipient` |
| `spam_complaint` | An accepted feedback-loop report names the delivery (see below). | `recipient` |
| `unsubscribe` | The recipient uses one-click unsubscribe ([tracking](/guide/tracking#one-click-unsubscribe)). | `recipient` |
| `manual` | An administrator or the provider suppression API adds it. | `console` or `api` |

Automatic hard-bounce suppression only considers a 5xx rejection of `RCPT TO` and has two tiers, by the enhanced status code:

| Rejection | Result |
| --- | --- |
| `5.1.1`, `5.1.10` or `5.1.3` (no such user, null MX for the recipient, bad address syntax) | Permanent entry |
| `5.2.1` (mailbox disabled) or `5.1.6` (mailbox moved) | Entry that **expires after 30 days** |
| `5.4.1` with the text "Recipient address rejected: Access denied" (Microsoft 365: no such recipient in the organization) | Entry that **expires after 30 days**. A `5.4.1` with any other text, or none recorded, adds nothing |
| A bare `550` with no enhanced status code | Entry that **expires after 30 days**, only if the remote reply text was recorded and does not look like a policy block |

Many servers, notably Exim, answer a policy or reputation rejection with a bare `550`, for example "sender verify failed" or "relay not permitted". To avoid suppressing a recipient for a problem on the sending side, a bare `550` is skipped when its reply text contains a policy word (`sender`, `relay...`, `prohibit...`, `polic...`, `block...`, `block list`, `blacklist...`, `black list`, `blocklist...`, `listed`, `spam...`, `reputation`, `rbl`, `dnsbl`, `dmarc`, `spf`, `dkim`, `rate`, `limit...`, `deny`, `denied`, `refused`, `helo`, `ehlo`, `ptr`, `rdns`, `reverse`, `dynamic`, `not allowed`, `not permitted`, or any word containing `auth` or `verif`). If the text carries an enhanced status code somewhere other than the start, such as `550 Message rejected (5.7.1)`, that code decides instead: only a `5.x.x` code from the table above suppresses, and the policy words are not consulted. A bare `550` is also skipped when no reply text was recorded (an older Edge, or a result replayed after a connection loss). The reply text is read only for this check and for `5.4.1`.

Nothing else is added: not `MAIL FROM` or `DATA` rejections (IP blocks, content), 4xx replies, other `5.1.x` codes, any `5.7.x` code, `5.2.2` (mailbox full), other bare 5xx codes, `null_mx`, `domain_not_found`, or an unverified bounce receipt. A DSN-based bounce path is not built yet.

An expiring entry shows **Expires** with its date in the console and `expires_at` in the admin API. A new qualifying bounce while it is active extends the expiry (never shortens it). Once the time passes the entry counts as absent everywhere: it is not listed or searched, it is not counted, it is not returned by the Postmark or Resend APIs, and it no longer blocks sends. An expired row is not purged immediately; the next write for that address replaces it. Entries of every other kind never expire.

Adding an address in the console while it has an active expiring entry makes it a permanent `manual` entry and reports it as added; the expiry is removed. The same add through the provider-compatible API reports the address as existing and leaves the entry as it is. Without that, a permanent bounce for the same address replaces a `manual` or expiring entry, and an expiring bounce never replaces a `manual`, permanent `hard_bounce`, `spam_complaint` or `unsubscribe` entry. A `spam_complaint` or `unsubscribe` replaces an expiring `hard_bounce`.

A recipient-originated entry **replaces a weaker one**, in this order of strength: `spam_complaint`, `unsubscribe`, permanent `hard_bounce`, `manual`, expiring `hard_bounce` (the exceptions are listed above). A later unsubscribe from a different message suppresses the address again. A repeated report changes nothing but a counter, so a replayed old report never restores a suppression an operator removed.

## Managing the list

In the console, open the app and choose **Suppressions**. You can filter by reason, search by address prefix or `@domain` for an exact domain, add up to 100 addresses at a time, and remove entries singly or in bulk. Removing a `spam_complaint` or `unsubscribe` entry, which is the recipient's own request, asks for an extra confirmation. Message detail links to **Find in suppressions** for a suppressed delivery and offers **Suppress recipient** for a failed one.

Searches and removals send the address in a request body, never in the URL, so addresses stay out of access logs. The admin API mirrors this: `GET /apps/{appId}/suppressions`, `POST .../suppressions` to add, `POST .../suppressions/search` and `POST .../suppressions/delete` (by suppression ID).

### Provider suppression APIs

Apps can manage their own list through the provider API they already use, with their app key. Only Postmark and Resend have such APIs; Mailgun and SendGrid do not.

- **Postmark.** `GET /message-streams/outbound/suppressions/dump` (filters: `SuppressionReason`, `Origin`, `fromdate`, `todate`), `POST .../suppressions` and `POST .../suppressions/delete`, at most 50 addresses per call. Only the `outbound` stream exists; any other is 422. Adds have reason `manual`. A `Customer`-origin entry can be removed, but entries created by the recipient side (hard bounce, spam complaint, unsubscribe) cannot, and report `Failed`. Only the console can remove them. A send where every distinct recipient is suppressed returns 422 with `ErrorCode` 406.
- **Resend.** `GET /suppressions` with `limit`, `after`, `before` and `origin` (`bounce`, `complaint`, `manual`).

Routes that put an address in a URL (Postmark `dump?EmailAddress=`, and Resend routes addressing a single entry) are not implemented, because ingress logs would record the address.

## Spam complaints and feedback loops

Mailbox providers can send abuse reports (ARF, RFC 5965) when a recipient marks a message as spam. Thinpost receives them at one global mailbox, `b+<token>@<main HELO name>`, on the edge's existing bounce listener. The name is the HELO name of the sending worker's main IP, as it last reported it. The mailbox can't be created before the worker has connected. If you rename the main IP, rotate the mailbox and register the new address.

Set it up in the console under **Operations, Feedback loops**:

1. Create the feedback mailbox. Rotating it replaces the address, and the old one stops receiving at once.
2. Add the reporters you expect to the **reporter allowlist** (at most 32 domains). It is empty by default, so nothing is accepted until you configure it.
3. Register the mailbox address with each provider's feedback program.

A report counts only when **both** of these hold:

- it has a valid DKIM signature whose `d=` equals or is a subdomain of an allowlisted reporter domain, and
- the original message embedded in the report has a `Message-ID` that belongs to an accepted delivery whose sender domain matches. When the original has a `Return-Path`, it must be one delivery's own bounce address, and an absent `Return-Path` is accepted only when the `Message-ID` identifies a single delivery, since reporters often redact it.

An accepted report records one `spam_complaint` suppression, one `complained` [webhook](/guide/webhooks) event and a feedback record, all in a single transaction, and leaves the delivery `accepted`. The address comes from the delivery's recorded recipient, never from the report. Reports are parsed in memory and never stored or logged. Rejected or ignored reports are acknowledged and only increment a daily counter, shown for 14 days. A closed gate, a failed commit or a temporary DNS failure makes the edge answer 451 so the sender retries.

Provider notes:

- **Yahoo** signs as `arf.mail.yahoo.com` and is registered per sending (DKIM) domain by that domain's owner.
- **Microsoft** registers per sending IP. Its report format and signer are not documented, so confirm both from the first real report and watch the `unauthenticated` and `uncorrelated` counters.
- **Gmail** has no per-message feedback loop; Postmaster Tools reports aggregates only.

## Next

- [Inbound mail](/guide/inbound)
- [Webhooks](/guide/webhooks)
