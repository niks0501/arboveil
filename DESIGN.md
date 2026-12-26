---
version: alpha
name: Arboveil website
description: The launch page and documentation of Arboveil, a command-line tool that gives every Git worktree its own local address. One address goes in, and separate glass prisms come out.
colors:
  primary: "#5de5bc"
  light:
    bg: "#f5f8fa"
    fg: "#11283c"
    muted: "#435d71"
    panel: "#ffffff"
    tint: "#edf4f8"
    line: "#cddae3"
    wire: "#8aa3b5"
    mint: "#006b58"
    cyan: "#006592"
    glow: "#e2f2ef"
    bad: "#a03414"
    shine: "#ffffff"
  dark:
    bg: "#0c1520"
    fg: "#eff7ff"
    muted: "#b1c7d9"
    panel: "#142435"
    tint: "#192b3d"
    line: "#30485c"
    wire: "#62829b"
    mint: "#63e4bf"
    cyan: "#79d7ff"
    glow: "#13343b"
    bad: "#ffad8e"
    shine: "#eff7ff"
  both:
    action: "#5de5bc"
    on-action: "#092d2a"
    action-edge: "#2dc69a"
    action-hover: "#84f2d0"
    on-action-hover: "#072820"
    code-bg: "#091421"
    code-fg: "#edf8ff"
    beam-auth: "#79d7ff"
    beam-billing: "#5de5bc"
typography:
  launch:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: clamp(38px, min(7vw, 8.7vh), 88px)
    fontWeight: 700
    lineHeight: 1.03
    letterSpacing: -0.037em
  chapter:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: clamp(32px, 5vw, 60px)
    fontWeight: 700
    lineHeight: 1.06
    letterSpacing: -0.032em
  page-title:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: clamp(34px, 4.6vw, 48px)
    fontWeight: 700
    lineHeight: 1.08
    letterSpacing: -0.032em
  section:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: clamp(24px, 2.8vw, 32px)
    fontWeight: 700
    lineHeight: 1.2
    letterSpacing: -0.025em
  title:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: clamp(22px, 2.6vw, 28px)
    fontWeight: 650
    lineHeight: 1.2
    letterSpacing: -0.02em
  lead:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: clamp(18px, 2vw, 21px)
    fontWeight: 400
    lineHeight: 1.48
  body:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: 17px
    fontWeight: 400
    lineHeight: 1.55
  body-strong:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: 17px
    fontWeight: 650
    lineHeight: 1.4
  detail:
    fontFamily: Public Sans, system-ui, sans-serif
    fontSize: 14px
    fontWeight: 400
    lineHeight: 1.45
  code:
    fontFamily: ui-monospace, Cascadia Code, Consolas, Menlo, monospace
    fontSize: 14px
    fontWeight: 400
    lineHeight: 1.6
rounded:
  row: 10px
  code: 16px
  note: 18px
  list: 22px
  tile: 28px
  capsule: 999px
spacing:
  unit: 4px
  gutter: 20px
  tile-gap: 16px
  tile-padding: 30px
  chapter: clamp(88px, 13vw, 144px)
  content: 1080px
  reading: 680px
  bar-inset: 12px
motion:
  answer: 320ms cubic-bezier(0.2, 0.8, 0.2, 1)
  request: 640ms cubic-bezier(0.3, 0.1, 0.3, 1)
  arrive: 900ms cubic-bezier(0.16, 1, 0.3, 1)
components:
  button-install:
    backgroundColor: "{colors.both.action}"
    textColor: "{colors.both.on-action}"
    typography: "{typography.body-strong}"
    rounded: "{rounded.capsule}"
    height: 48px
    padding: 0 24px
  button-install-hover:
    backgroundColor: "{colors.both.action-hover}"
    textColor: "{colors.both.on-action-hover}"
  navigation-bar:
    backgroundColor: "{colors.light.panel}"
    textColor: "{colors.light.muted}"
    typography: "{typography.detail}"
    rounded: "{rounded.capsule}"
    height: 52px
  request-dock:
    backgroundColor: "{colors.light.panel}"
    textColor: "{colors.light.muted}"
    rounded: "{rounded.capsule}"
    padding: 5px
  tile:
    backgroundColor: "{colors.light.panel}"
    textColor: "{colors.light.fg}"
    rounded: "{rounded.tile}"
    padding: 30px
  code-block:
    backgroundColor: "{colors.both.code-bg}"
    textColor: "{colors.both.code-fg}"
    typography: "{typography.code}"
    rounded: "{rounded.code}"
    padding: 18px 20px
  note:
    backgroundColor: "{colors.light.glow}"
    textColor: "{colors.light.fg}"
    rounded: "{rounded.note}"
    padding: 18px 20px
---

# Arboveil website design

This file is the source of truth for how the Arboveil website looks, moves and
speaks. It covers the site in `site/` only. Arboveil itself is a command-line
tool, so its output has no visual design to govern.

When this file and the site disagree, one of them is a bug. Change this file
first, then the code, in the same pull request.

## Overview

**One address goes in. Separate prisms come out.** Arboveil sits behind one
local port and gives each Git worktree its own address, services, data and
inbox. The logo already draws that: three glass prisms, each with its own line,
meeting at one point. The website brings the logo to life. A visitor sends a
request from the meeting point, watches it travel, and sees one prism fail
while its neighbour stays lit.

The page is built the way Apple builds a product launch page:

- One idea fills one screen. A short headline states it, one sentence explains
  it, and one picture proves it.
- The product is the picture. Nothing is there only to decorate.
- Size and space do the work that boxes, rules and labels do on other sites.
- Glass belongs to controls that float. Content sits on plain, solid surfaces.
- The page moves when the visitor scrolls or presses, and rests otherwise.

It borrows Apple's method, never Apple's things. No Apple logo, typeface, icon,
photo, slogan or page artwork appears here, and no Apple typeface is named in a
font stack.

## Colors

These values were already on the site before this design. The design gives them
clearer jobs and adds none. `shine`, `beam-auth` and `beam-billing` are second
names for values already in the list, so a role can be read from its name.

| Token | Job |
| --- | --- |
| `bg` | The page, and every second chapter |
| `panel` | White chapters in light, raised surfaces, the navigation bar and the dock |
| `tint` | The third chapter surface, quiet buttons and rows inside a panel |
| `fg`, `muted` | Headlines and values; everything that explains them |
| `line`, `wire` | Hairlines; prisms and wires that carry nothing yet |
| `cyan` | The auth prism, and links |
| `mint` | The billing prism, a healthy answer, and the chosen option |
| `bad` | A failed request, and nothing else |
| `glow` | The surface behind a chosen option or a note |
| `action`, `on-action` | The one filled button: Install |
| `code-bg`, `code-fg` | Commands and Arboveil's own output, the same in both themes |
| `beam-auth`, `beam-billing` | The light inside a prism, the same in both themes |

**One filled button per view.** Only Install is filled. Every other action is a
link or a quiet button on `tint`. On the home page the bar's Install is a quiet
button on `tint`, because the opening and the close hold the filled one. Every
other page keeps the filled bar Install as its only one.

**Colour never speaks alone.** A failed prism also reads `500 /boom`, and a
chosen worktree also has a filled dot.

**Transparency is mixed from a token**, as in
`color-mix(in srgb, var(--panel) 80%, transparent)`. Never write a new colour to
get a lighter one.

**One night scene.** The sleep chapter uses the dark tokens in both themes. The
navigation bar takes the dark tokens while it is over that chapter.

Text contrast on every surface where it appears, lowest first: light theme
`cyan` on `glow` 5.55:1, `mint` on `glow` 5.60:1, `muted` on `glow` 5.97:1. Dark
theme `bad` on `glow` 7.34:1. The Install button is 9.43:1. `wire` is 2.47:1 on
the light page, so it never carries text or the only sign of a state.

The nine release diagrams in `docs/diagrams/` use their own close colours. They
belong to published releases and are locked by hash, so this file does not
govern them.

## Typography

**Public Sans** sets every word. It is open (SIL Open Font License), served from
the site itself as one 27 KB variable file, and keeps `I`, `l` and `1` apart.
Its licence file ships beside it. Commands, addresses, status codes and file
names use the visitor's own monospace face.

- `launch` is for the home headline only: two short sentences, one per line,
  balanced. On phones the second may take two lines.
- `chapter` opens each home chapter. `page-title` opens each documentation page.
- `section` opens a section of a documentation page.
- `title` names a tile, a limit or a prism.
- `lead` follows a headline. It is one or two sentences, at most 34em wide.
- `body` is 17px. `detail` is 14px and is the smallest size for a sentence.
- Navigation labels, group names and addresses under a prism may be 12.5–13px.
  Every other size is one named here, and text inside a sentence, a row or a
  headline takes the size around it.
- Names of commands, settings, flags and files are monospace wherever they
  appear: in headings, links and sentences. A flag never breaks across lines
  outside a command block.
- Tracking tightens only on headlines, never below -0.04em.
- Use sentence case everywhere. Never use all capitals, a small label above a
  headline, or gradient text.

An address never breaks across lines in the opening or in a tile. If it does
not fit, it gets smaller. In a command block it may wrap.

## Layout

The home page is eight chapters in this order. Each has a job the others do not.

1. **Opening.** Headline, one sentence, Install, and the live replay. All of it
   fits the first screen at 1280×720 and at 390×800.
2. **Two branches. One port.** Two copies collide on `localhost:3000`. Scrolling
   pulls them apart and joins them to one Arboveil address.
3. **What each branch gets.** Four uneven tiles, each showing a real address,
   file, message or package pool.
4. **It stops before work is lost.** The real refusal from `arboveil wt rm`.
5. **Quiet for 15 minutes? It sleeps.** The night scene, with a slider.
6. **What it does not do.** Four limits in plain words, and a link to all.
7. **Pick one way to install.** Scoop, Homebrew or npm, with copy buttons.
8. **Start with two branches.** The logo and two ways on.

- Chapters change surface (`bg`, `panel`, `tint`) instead of using rules.
- Content is at most 1080px wide, with at least 20px at each side.
- Alignment follows the chapter: centred for the opening, the scroll scene, the
  install and the close; left-aligned wherever there is something to read.
- Tiles sit on a 12-column grid as 7+5, then 5+7. Never use a row of equal
  cards with an icon on each.
- Documentation has three columns: topics (196px), reading (at most 680px), and
  this page (168px). Below 940px only the reading column stays, and topics fold
  into one button.
- Nothing scrolls sideways at 320px or wider.

## Elevation & Depth

There are two layers. **Content** is solid and flat. **Controls** float.

The navigation bar is the only glass: `panel` at 80%, blurred 22px, with a 1px
`line` edge. It sits 12px from the top. Where a browser cannot blur, or the
visitor asks for less transparency, it is solid `panel`. The request dock uses
the same capsule but stays solid, because nothing passes behind it.

Never put glass on glass, on a tile, or behind a paragraph. Shadow appears once,
under the two windows in the scroll scene, because one covers the other.

The prisms are drawings of glass, not glass surfaces. Each is an SVG built from
tokens: two tinted faces, a bright top, one stem and one ball. Its light is the
only glow on the site, and it means a request is being served.

## Shapes

- `capsule` is for things you press: buttons, the bar, the dock, tab sets.
- `tile`, `list`, `note` and `code` are for things you read. The larger the
  surface, the larger the corner.
- A shape inside another has the smaller corner.
- The hexagonal prism belongs to a worktree. Never use it as a pattern, a bullet
  or a background.
- Icons are 24-unit line drawings, 1.8 units wide with round ends, drawn for
  this site. An icon supports a word. Only Search and Theme stand alone, and
  both have a spoken name.

## Motion

- **Arrive.** The three prisms rise once, 90ms apart, when the home page opens.
- **Request.** Light runs from the dock up one wire. The prism and its status
  change when it lands, not before.
- **Pull apart.** The scroll position sets the scene directly. The page never
  takes over the scroll, and the scene plays backwards on the way up.
- **Sleep.** At 15 minutes the light goes out. A visit brings it back.
- **Answer.** Presses and hovers take 320ms.

Nothing else moves. Nothing loops, and nothing fades in on scroll.

With reduced motion, or with JavaScript off, nothing animates. The scroll scene
stands still in its final state with all three captions showing, and the page
reads in full.

## Voice

Write for a developer who has never heard of Arboveil.

- A headline is two to seven words and says what happens: "It stops before work
  is lost."
- Use plain verbs. Say "address" before "origin", and "worktree" only once the
  reader has seen what one does.
- Show the real thing: a recorded address, a real error code, a command that
  works when pasted.
- **Claim only what the code does.** Each claim on the home page must hold for
  every release the site still serves. Name the condition in the same tile:
  "Off until you choose one."
- Limits stay on the home page. Never call Arboveil a sandbox or a firewall.
- Label the replay as a replay, and say that nothing runs on the visitor's
  computer.
- No testimonials, invented numbers, superlatives, exclamation points or emoji.

## Components

**Navigation bar.** Logo and version, then Docs, Reference, Limits and What's
new, then Search, Versions, Theme and Install. The current page is `mint` and is
marked for screen readers. Below 940px the links, Versions and Theme move into
Menu, which Escape closes. The first Tab stop is "Skip to content".

**Prism.** One per worktree: `cyan` for auth, `mint` for billing, `wire` for the
visitor's own. States are healthy, failed (`bad`), asleep (no light) and unused.
The name, status and address above it are the button, never the drawing alone.
On phones the full address of the chosen prism shows once, on one line above the
three names.

**Request dock.** Three choices: Check it, Break it, Send mail. The result
appears below it in one sentence and is announced politely. The full capture and
its source open from "See the full capture".

**Tile.** A `title`, one or two sentences, then the evidence at the bottom.

**Refusal panel.** Shows Arboveil's own words under three plain questions: what
happened, why, and what to do next.

**Release notes.** Each release lists its changes under category headings, with
breaking and security notes first. The counts at the top link to those headings.
An entry shows its title, its impact and any first-fix link. Its example, guide
and sources fold under "Example, guide and sources", which opens for a link to
the entry or for search text found only inside it. An entry title takes the
`lead` size at weight 650.

**Command block.** One command or one step, with a Copy button that has a spoken
name and confirms with "Copied". If the clipboard is blocked, it selects the
text and says so. On phones the button sits above the command, never over it.
In the dark theme every command block has a 1px `line` edge, because `code-bg`
nearly matches `bg`.

**Tabs.** Arrow keys move between them. Without JavaScript every panel shows.

**Steps.** A numbered list in one `panel`. The first step is open, and "Expand
all" opens the rest. Each step ends with what to check.

**Note.** `glow` with `fg` text, for safety and scope. No icon, no side stripe.

**Focus.** A 3px `cyan` ring, 3px away, on everything that can take focus.

## Do's and Don'ts

- Do prove each claim with something Arboveil printed.
- Do keep one idea and one picture in each chapter.
- Do check both themes, 320px, the keyboard and reduced motion.
- Do keep every page complete with JavaScript off.
- Don't add a colour. If a new one is truly needed, change this file first and
  measure its contrast.
- Don't use glass outside the navigation bar.
- Don't fill a second button.
- Don't load fonts, scripts or pictures from another site.
- Don't copy Apple's typeface, icons, pictures or wording.
- Don't restyle the release diagrams or change a published release's text here.

## Keeping this true

`npm test` in `site/` compares this file with `site/src/style.css`. It fails
when a colour differs between the two, when a colour is missing from either, or
when any other file under `site/src` contains a colour value of its own. Print
styles are the one exception.
