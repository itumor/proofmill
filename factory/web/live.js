// Shows news on an open page. Without this script every page still works, after a reload.
"use strict";
const every = 5000;
const note = document.getElementById("live");
let tag = null, seen = null;

function say(text, link) {
  note.textContent = text;
  if (link) {
    const a = document.createElement("a");
    a.href = location.href;
    a.textContent = link;
    note.append(" ", a);
  }
}

// busy: a person reads, types or aims here, so nothing may move under their hand.
function busy(main) {
  return main.contains(document.activeElement) && document.activeElement !== main
    || String(getSelection()) !== ""
    || main.querySelector("a:hover, button:hover, summary:hover") !== null;
}

async function look() {
  // Nothing comes to a form from outside, and what somebody typed must stay.
  if (document.hidden || document.getElementById("main").dataset.live === "off") return;
  let answer;
  try {
    answer = await fetch(location.href, { redirect: "manual", headers: tag ? { "If-None-Match": tag } : {} });
  } catch {
    say("The factory does not answer. This page may be old.");
    return;
  }
  if (answer.type === "opaqueredirect") { // the login has ended
    say("You are logged out.", "Log in again");
    return;
  }
  if (answer.status === 304) {
    say("");
    return;
  }
  if (!answer.ok) {
    say("The factory cannot show this page now.", "Reload");
    return;
  }
  const page = new DOMParser().parseFromString(await answer.text(), "text/html");
  const next = page.getElementById("main");
  const main = document.getElementById("main");
  if (next.innerHTML === (seen ?? main.innerHTML)) {
    tag = answer.headers.get("ETag");
    say("");
    return;
  }
  // Never swap a page on which somebody decides: the plan under the button would be another one.
  if (main.dataset.live === "ask") {
    say("Something changed since you opened this page.", "Load the new state");
    return;
  }
  if (busy(main)) return; // try again at the next look
  const open = [...main.querySelectorAll("details[open][id]")].map((d) => d.id);
  seen = next.innerHTML;
  main.replaceChildren(...next.childNodes);
  document.title = page.title;
  const pages = document.getElementById("pages");
  if (!pages.contains(document.activeElement)) pages.replaceWith(page.getElementById("pages"));
  for (const id of open) document.getElementById(id)?.setAttribute("open", "");
  tag = answer.headers.get("ETag");
  say("");
}

setInterval(look, every);
document.addEventListener("visibilitychange", look);
