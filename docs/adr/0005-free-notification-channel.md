# 0005: Push through ntfy by default, SMS behind the same interface

**Status:** accepted

## Context

The original idea was "texts you when the plant needs water". Every SMS gateway (Twilio, Vonage, AWS SNS SMS) needs a paid account and, in Canada and the US, sender registration. A portfolio project and a household should not need either to work.

## Decision

Alerts go through a `Notifier` interface ([internal/notify](../../backend/internal/notify/notify.go)) with four implementations:

- **ntfy** (default): free and open source; phone apps for Android and iOS; self-hosted in the compose file so no account and no third party is involved. Pointing `NTFY_URL` at `https://ntfy.sh/<long-random-topic>` uses the free public server instead (anyone who guesses the topic can read it, hence the long random name).
- **Email** over SMTP, for people who prefer it.
- **Webhook**, which covers Home Assistant, Discord, Slack and most SMS gateways' HTTP APIs.
- **Log**, always on.

`Multi` fans out to all configured channels, and one failing channel does not block the others. Each alert is stored before it is sent and marked delivered (or with its error) afterwards, so a notification outage loses the push, not the alert.

## Consequences

Adding SMS later is one struct with a `Notify` method and an environment variable. Nothing else changes.
