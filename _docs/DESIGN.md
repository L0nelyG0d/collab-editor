# Design: "many inks on one page"

Direction from the frontend-design skill (user decision 2026-12-05). The subject is a shared manuscript: each person writes in their own ink.

## Color
| token | value | use |
|---|---|---|
| desk | #DDE3EA | app background, cool grey-blue |
| page | #FFFFFF | the sheet and panels |
| ink | #16202E | text |
| ink-soft | #536072 | secondary text |
| blue | #2142C4 | primary actions, links, focus |
| inks | #C2255C #08775A #A85400 #6D3BD1 #0B6E99 | one per collaborator: cursor, selection, name, margin tick |

## Type
- Document and headings: Literata (`@fontsource-variable/literata`), body 18px/1.65, measure at most 68 characters.
- Interface: Schibsted Grotesk (`@fontsource-variable/schibsted-grotesk`), 14px and 16px. Sentence case everywhere.

## Layout
```
Editor:  [title ............ status  people  share]
              | margin |        page (centred, left-aligned text)        | side panel (comments, versions) |
Dashboard: a left-aligned list of documents (title, owner, role, last edit); one "New document" button.
Log in:    left: the form. right: a sheet where two inks write a sentence (the one animated moment).
```

## Signature
The margin: beside the page, a tick in each collaborator's ink marks the line they are on. Everything else stays quiet.

## Rules
Radius: 2px for the page, 6px for controls. One shadow, on the page only. No all-caps labels, no gradients.
Responsive to 360px, visible keyboard focus, `prefers-reduced-motion` respected, text contrast at least 4.5:1.
Errors say what happened and how to fix it; an empty list invites the first action.
