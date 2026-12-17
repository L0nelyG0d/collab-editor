# Competitive teardown (Refs #333)

Status on 2026-12-17. Four tools our interviewees actually used ([cusdev-log.md](cusdev-log.md), [cusdev-synthesis.md](cusdev-synthesis.md)). Every price and limit below comes from the vendor's own public page, linked in the row; prices are US list prices on 2026-12-17 and change by region and over time. Where a vendor publishes nothing (retention, revenue per user, margins), the cell says **not public**. Nothing here is a measurement of ours.

## Who uses what (from the 15 interviews)

| Tool | Interviewees | Pain they reported |
|---|---|---|
| Google Docs / Sheets | 7 (P01, P03, P05, P08, P10, P11, P13) | Deleted text restored from version history (P01), view-only teammate (P05), screenshots shift text (P08), phone editing (P10), unnoticed comment (P13) |
| Microsoft Word / Excel | 3 (P04, P07, P15) | Two copies sent over Telegram (P04), formula overwritten (P07), fonts and tables move between Mac and Windows (P15) |
| Notion | 2 (P06, P14) | Slow on a poor connection, unsure if saved (P06), new teammate did not know where to write (P14) |
| Overleaf | 1 (P12) | Partner's edit broke the build (P12) |

Paid by the interviewee: 0 of 15. Paid plan covered by someone else: 4 (family Microsoft 365, a sister's Canva Pro, university Microsoft accounts).

## Teardown

| | Google Docs | Microsoft Word for the web | Notion | Overleaf |
|---|---|---|---|---|
| **Free entry** | Free with a personal Google account. [Workspace for Education Fundamentals](https://edu.google.com/intl/ALL_in/workspace-for-education/editions/education-fundamentals/) is no cost for qualifying schools and universities | Free with a Microsoft account; 5 GB OneDrive, files saved and shared from OneDrive ([Microsoft support](https://support.microsoft.com/office/what-s-the-difference-between-a-paid-microsoft-365-subscription-and-the-free-web-apps-7c813f33-d3bf-4e5b-9b92-dcab8ae910d2)) | Free plan $0. Students and teachers with a school email get the Education plan (Plus features, one member) for free ([Notion for education](https://www.notion.com/help/notion-for-education)) | Free plan: 1 collaborator per project, 10-second compile timeout ([plan limits](https://docs.overleaf.com/getting-started/free-and-premium-plans/plan-limits.md)) |
| **Paid plans** | Business Starter $7 / user / month (annual) or $8.40 (flexible); Standard $14 / $16.80; Plus $22 / $26.40 ([Google Workspace pricing](https://workspace.google.com/pricing)) | Microsoft 365 Personal adds desktop apps and 1 TB; price varies by country ([Microsoft support](https://support.microsoft.com/office/what-s-the-difference-between-a-paid-microsoft-365-subscription-and-the-free-web-apps-7c813f33-d3bf-4e5b-9b92-dcab8ae910d2)) | Plus $10 / seat / month, Business $20, Enterprise custom; yearly billing saves up to 20% ([Notion pricing](https://www.notion.com/pricing)) | Student (10 collaborators, enrolled students), Standard (10), Pro (unlimited); prices vary by currency ([Overleaf plans](https://www.overleaf.com/user/subscription/plans)) |
| **What pushes a team to pay** | Organisation features of the Business plans ([Google Workspace pricing](https://workspace.google.com/pricing)) | Desktop apps and storage | More than one member on a workspace: a multi-member Free workspace has a limited number of blocks; page history 7 days on Free, 30 on Plus, 90 on Business ([Notion pricing](https://www.notion.com/pricing)) | More than one co-author on a project: the free plan allows 1 collaborator |
| **Onboarding friction** | Low: most students already have a Google account; a shared link opens the document | Low with a university account (P04, P15); files must live in OneDrive | Medium: a new teammate did not know where to write (P14) | Medium to high: LaTeX; a syntax error stops the PDF (P12) |
| **Retention hooks** | Documents and comments live in the user's Drive; the university or class representative creates the document (P10) | University and family accounts (P04, P07, P15); templates handed out by teachers (P15) | Workspace with tasks and plans next to the text (P06) | Formula-heavy theses already written in LaTeX (P12) |
| **Unit economics** | Not public per product | Not public per product | Not public | Not public |

## What this means for collab-editor

- The free tier is the baseline. All four have a free way in that covers a student group, and 0 of 15 interviewees pay. A paid student plan has nothing to stand on (see [kill-pivot-criteria.md](kill-pivot-criteria.md)).
- Where we differ today: live co-editing with no copies, an offline copy that merges on reconnect, sharing by role with access requests and an owner notification (`docs/specs/PRD.md`). These match five of the pains we heard (P04, P05, P06, P09, P13), but none of them is unique: Google Docs also co-edits live and has version history.
- Not validated: that anyone moves from Google Docs to us. That is the first thing the 15 agreed test sessions have to show.
