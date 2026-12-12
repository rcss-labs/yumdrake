# Find anything with the keyboard

The command palette jumps you to a page, job, service, environment or run without going through the sidebar. Press **Cmd+K** on macOS or **Ctrl+K** elsewhere, or select **Search** in the sidebar. Start typing, pick an entry and press Enter.

## What it finds

- **Pages**: every screen you may open, plus **Your profile**. Admin screens appear only for people who see the admin area.
- **Jobs**: by title, folder or job id. Select one to open its job page.
- **Services**: by name, with the environments they are in. Services appear only for people with `view_inventory`, the same as on the inventory screen.
- **Environments**: by name or label. Selecting one opens **Runs** filtered to that environment.
- **Runs by number**: type `42` or `#42` and the run comes first in the list. The run opens on its page.

## Actions

Some entries are actions. They only open a screen. Nothing runs until you confirm it there.

- `Run <job>` opens the job's **Run** tab, the same as selecting the job and then **Run**. See [Deploy from the web](deploy-from-the-web.md).
- `Freeze <environment>` opens the freeze form with that environment already chosen. Nothing is created until you save the form. See [Freeze an environment](freeze-an-environment.md).
- **Ask Yumdrake** opens the assistant. It used to be on Cmd+K itself, and it still has its button in the sidebar.

The palette shows an action only when you may use it: a run action needs `run` for the job's label, environment and folder, and a freeze action needs `freeze` for the environment. Entries you may not use are hidden. The palette only hides them: the server checks again when you submit the action.

## Fill the run form in plain words

Type what you want to deploy in plain words, two or more, such as `deploy web 1.4.2 to qa`. The palette then offers an entry, `Fill the run form: "deploy web 1.4.2 to qa"`. Pick it and the job's **Run** tab opens already filled in, with a banner: `Filled in from "deploy web 1.4.2 to qa". Check everything, then press Run.`

The fill entry is the last entry in the list. When your words also match pages or jobs, press End or the arrow keys to reach it before Enter.

- The assistant reads the words into a job, an environment, input values and versions.
- Nothing runs until you press **Run**. Plans, approvals, change windows, freezes and every check apply as they always do.
- Only jobs you may start (`run`) and may use the assistant on (`use_assistant`) are offered to it, with only the environments you may start them in. It also sees only environments whose label the data policy lets the provider see.
- The server checks the answer. A job or environment outside that list is dropped. An input value that the job's rules refuse (wrong type, outside its minimum or maximum, not one of its options, or containing braces), and an unknown input, group or service, are listed under **Not filled in:** and never filled.
- A version that the environment does not offer is named in the banner.

When the assistant is unsure, the palette shows the two closest matches under **Which one did you mean?** and you pick one. It is unsure when its best reading has a confidence below 0.7, or when the top two readings are within 0.2 of each other. When nothing matches, the palette says so in one line.

When the assistant is not set up, switched off, you have no access to it, or the monthly budget or your daily allowance is used up, the palette works as before and shows one line: `Fill the run form from plain words is off: <reason>.`

Each request counts against the same budget and per-person limits as the chat. It appears in the assistant usage and activity pages as the task **Fill the run form (palette)**, and the audit log records it as `assistant.palette` without your words. See [Turn on the assistant](turn-on-the-assistant.md).

## Recent entries

Entries you have chosen are listed first, tagged **Recent**. The list holds the last 8 choices. It is kept for you alone, in this browser only, so another computer or another person starts with its own list. An entry you can no longer open disappears from the list.

## Keyboard shortcuts

| Key | What it does |
| --- | --- |
| Cmd+K (macOS) or Ctrl+K | Open the palette. It does nothing while another dialog is open. |
| Up, Down | Move through the entries. The list wraps around. |
| Home, End | Jump to the first or the last entry. |
| Enter | Open the highlighted entry and close the palette. |
| Esc | Close the palette. Focus returns to where you were before you opened it. |

You can also select an entry with the mouse, or select **Search** in the sidebar to open the palette.
