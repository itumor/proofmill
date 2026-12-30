# Design brief: the web panel

This is for whoever gives the panel a better look, a person or an agent such as Codex. It says what the
panel is for, what is wrong with it today, what you may change, and how to see your work.

## What the panel is for

Proofmill takes a ticket, lets a model write the change, checks it, opens a request and may merge it.
The panel answers three questions, in this order:

1. **Does something need me?** Often the answer is no, and then the page must say so at a glance.
2. **What is happening now?** Which jobs run, at which station, and what holds them up.
3. **Can I trust it?** What became of each ticket, what it cost, and the proof for every step.

Its readers are a team lead who looks in twice a day, often on a phone, and an engineer who wants to
know why one job failed.

## How it looks today

The folder [today](today) holds pictures of the panel with invented jobs.

| Page | Pictures | What is wrong |
|---|---|---|
| Jobs, the first page | [desktop](today/jobs.jpg), [dark](today/jobs-dark.jpg), [phone](today/jobs-phone.jpg) | Four blocks come before the jobs. All rows weigh the same, so twelve merged jobs hide the four that matter. SHOP-116 broke the main branch and still looks green in its row. Times are long and in UTC. |
| One job | [repair](today/job-repair.jpg), [waits](today/job-waits.jpg), [broke something](today/job-broken.jpg), [phone](today/job-repair-phone.jpg) | It reads like a form. The answer to "why did it fail" stands far below, in a closed box. Plan, attempts and records have the same rank. |
| Approvals | [desktop](today/approvals.jpg) | The most serious decision in the product has no weight, and the risk is one word. |
| Results | [desktop](today/results.jpg) | Three tables side by side and no main number. |
| Cost | [desktop](today/cost.jpg) | The chart is plain, and the limit is hard to see. |
| Autonomy | [desktop](today/autonomy.jpg) | It overlaps with Automation, and the names are easy to mix up. |
| Setup | [desktop](today/setup.jpg), [phone](today/setup-phone.jpg), [project](today/project.jpg), [automation](today/automation.jpg), [models](today/models.jpg) | Long forms, and half of the page stays empty. |

Keep what works: the line with the seven stations. It is the one picture that explains the product.
You may draw it in another way.

## What we want

- The first page shows in five seconds whether a person is needed.
- A job tells its story from top to bottom: what was asked, what happened, how it ended, the proof.
- It looks like a tool that somebody trusts with their main branch: calm, exact, with a character of its own.
- No look from a kit: no rows of equal rounded cards, no gradients, no small capitals above each heading.
- Words stay plain, and every state has a word next to its colour and sign.

## Rules

- **Change only** `factory/web/*.html`, `factory/web/style.css`, `factory/web/live.js` and this folder. A
  test that names a word or a class that you changed may follow. If a page needs a value that it does
  not get, write that into the request instead of changing the Go code.
- **No framework, no build step, no dependency.** The program carries these files inside itself and
  runs without internet.
- **No style and no script inside the HTML,** and nothing from another server. The panel forbids it
  (`Content-Security-Policy`), and that header stays as it is.
- **Fonts** come from the system. If you have a strong reason for one font file, say so in the first step.
- **Every page works without JavaScript.** `live.js` only refreshes the page.
- **Do not change** the addresses, the names of form fields, the hidden fields, the second step
  ("Review the change") or the word that a dangerous button asks for. They are part of the protection.
- **Text of a ticket or a model is not to be trusted.** Leave the escaping of the templates and the
  functions `t` and `clean` where they are.
- Light and dark, 390 px to 1440 px wide, all of it with the keyboard, contrast of WCAG AA, and no
  motion for people who turned it off.

## Work in two steps

**Step 1, the direction.** Change only the first page, the page of one job, and the parts they share
(colours, type, header, buttons). Write `docs/factory/design/direction.md`, one page: the colours, the
type, the layout and why. Open the request as a draft and stop. A person decides.

**Step 2, the rest.** After the yes, bring the other pages into the same look in the same request.

## See your work

Setup, with internet. It needs Go and Node 20 or newer:

```bash
go mod download
npm install --prefix "$HOME/shots" playwright
(cd "$HOME/shots" && npx playwright install --with-deps chromium)
```

After that no internet is needed:

```bash
sh docs/factory/design/look.sh /tmp/look
```

It builds the panel, fills it with invented jobs and puts a picture of each page into `/tmp/look`, on a
desktop, on a phone and in the dark. It also names each page that is wider than the screen. Look at the
pictures before you say that something is done.

Before the request:

```bash
go vet ./factory/web/...
go test ./factory/web
```

The request says what changed for the reader, shows pictures from before and after, and names what
you did not check. Nobody merges it but a person.
