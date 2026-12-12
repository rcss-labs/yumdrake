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

- **Run <job>** opens the job's **Run** tab, the same as selecting the job and then **Run**. See [Deploy from the web](deploy-from-the-web.md).
- **Freeze <environment>** opens the freeze form with that environment already chosen. Nothing is created until you save the form. See [Freeze an environment](freeze-an-environment.md).
- **Ask Yumdrake** opens the assistant. It used to be on Cmd+K itself, and it still has its button in the sidebar.

The palette shows an action only when you may use it: a run action needs `run` for the job's label, environment and folder, and a freeze action needs `freeze` for the environment. Entries you may not use are hidden. The palette only hides them: the server checks again when you submit the action.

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
