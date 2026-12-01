---
name: check-page-responsive
description: Check how a page looks and behaves at phone, tablet and desktop widths. Use when the user asks whether a page is responsive, mobile-friendly, looks right on a phone or tablet, has horizontal scrolling or overflow, or when a CSS or layout change could break at another width. Runs OpenBase's check_page (mobile, tablet, desktop with a screenshot each) and pixel-compares against a baseline when there is one.
---

# Check a page at every width

## Quick check

1. `session_create` (attach a tunnel first for a local dev server:
   `openbase tunnel <port>`, `tunnels_list`, `tunnel_attach`).
2. `check_page url=<page>`. It loads the page at mobile, tablet and desktop
   sizes in a throwaway context and reports, per size: the URL the load ended
   on and its verdict (so a redirect to a sign-in page is not mistaken for the
   page), console errors, exceptions, failed requests, horizontal overflow
   (with the elements that stick out), low-contrast text, accessibility
   problems, and a screenshot.
3. Look at each screenshot yourself as well: stacked elements, cut-off text,
   a menu that does not collapse, tap targets that are too small.

## A specific width

`session_create viewport=390x844` (or `check_page viewports=[390x844]`), then
`navigate` and `screenshot fullPage=true`. Use this for a breakpoint the user
named.

## Before and after

When a layout change should leave other pages untouched:

1. Before the change (or on the main branch):
   `visual_baseline_save name=<set> label=<page> url=<page> viewports=[mobile,tablet,desktop]`.
2. After it: `visual_compare name=<set> label=<page>`. Failing shots return a
   diff image with changed pixels in red.

## Report

Per width: ok or the problems found, with the element (`ref` or selector)
that overflows and the screenshot links. If you fixed something, run
`check_page` again and say it is clean. `session_release` when done.
