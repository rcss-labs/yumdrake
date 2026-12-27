# Subscribe to the calendar

Google Calendar, Outlook and Apple Calendar can subscribe to a private link and show the freezes and upcoming scheduled runs of Yumdrake next to your own events. You make the link once on the **Calendar** page, paste it into the app, and the app keeps it up to date.

## What you get

The feed holds two kinds of event, for the range from 30 days ago to 60 days ahead:

- **Freezes.** A freeze is titled `Freeze: <environment>`, with the jobs in brackets when it names specific jobs. A freeze is a timed event over its exact period (an all-day event only when it starts and ends exactly at midnight UTC).
- **Scheduled runs.** Each firing of an active schedule is a 15-minute event at the time it will fire, titled `<job title> in <environment>`. When the job has no title, the job id is used. The feed shows at most 100 firings per schedule and 1000 in all, soonest first, so a very frequent schedule shows only its next firings.

Runs that already happened are not in the feed. Paused schedules are not in it either, because they will not fire.

The feed follows the filters you choose on the page: the link carries them as `environment` and `label` in its address, so choose them before you make the link. A link holds one environment and one label at most. When you choose several, or use another filter, the panel says what the link leaves out.

## Make the link

1. Open **Calendar** in the sidebar.
2. Choose the **environment** and the **label** you want in the feed, in the filters at the top of the page. Choose none to see everything.
3. In the **Subscribe** panel, choose **Make a link**.
4. Choose **Copy link** and keep it somewhere safe. The link is shown only once, right after you make it.

Making a link again replaces the old one, and the old one stops working at once. One person has one link at a time.

## Add it to your calendar app

Each app refreshes subscriptions on its own schedule, not when Yumdrake changes. Google Calendar can take several hours to show a change. Yumdrake suggests an hourly refresh.

**Google Calendar**

1. In Google Calendar, next to **Other calendars**, choose **+**, then **From URL**.
2. Paste the link.

**Outlook**

1. In Outlook on the web, choose **Add calendar**, then **Subscribe from web**.
2. Paste the link.

**Apple Calendar**

1. In Apple Calendar, choose **File**, then **New Calendar Subscription**.
2. Paste the link.

## Keep the link private

The link is the only thing that lets someone read your feed: there is no password or sign-in on it. Treat it like a password. Do not post it in a chat, a ticket or a shared document, and do not put it in a calendar you share with others.

If the link may have leaked, make a new one on the **Calendar** page (**Make a new link**). The old link stops at once. To stop the feed altogether, turn it off in the same panel. Yumdrake keeps only a hash of the link, so it cannot show the link again after you leave the page; the panel shows when the link was made and when it was last used.

## When the feed stops

Every time an app fetches the feed, Yumdrake checks you again. The feed stops at once, and the app receives no events, when:

- your account is **disabled** or **deleted**;
- you signed in with SSO and your last sign-in is older than the limit your administrator set (168 hours by default). Sign in again through your identity provider; the same link works again after that;
- you turned the link off or made a new one.

## Troubleshooting

- **The app says the calendar cannot be found (404).** The link was replaced or turned off, or your account is disabled, deleted, or needs a new SSO sign-in. Make a new link if you turned it off or lost it; otherwise see the list above. Yumdrake gives no more detail on purpose, so a 404 never shows whether a link exists.
- **The app says too many requests (429).** Yumdrake accepts at most 10 fetches of your feed in 10 minutes, counting every app that uses the link. Wait a few minutes and the app will fetch again.
- **Changes take a long time to appear.** This is the app's refresh schedule, not Yumdrake. Google Calendar can take several hours.
