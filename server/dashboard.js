// Switches views in place, so changed numbers roll to their new values. The
// server still renders every view: this fetches it and patches the page, and
// without this script the links simply load the page.
import "./scritto.js";

// A <scritto-text> renders only the value it is given, not its text, and
// appends its own text node on upgrade.
function seed(root) {
  for (const el of root.querySelectorAll("scritto-text")) {
    if (el.value !== "") continue;
    const text = el.textContent;
    while (el.childNodes.length > 1) el.firstChild.remove();
    el.value = text;
  }
}

// morph makes a look like b, keeping a's elements wherever the two match.
function morph(a, b) {
  if (a.nodeType !== b.nodeType || a.nodeName !== b.nodeName) {
    a.replaceWith(document.importNode(b, true));
    return;
  }
  if (a.nodeType === Node.TEXT_NODE) {
    if (a.data !== b.data) a.data = b.data;
    return;
  }
  if (a.nodeType !== Node.ELEMENT_NODE) return;
  for (const { name } of [...a.attributes]) if (!b.hasAttribute(name)) a.removeAttribute(name);
  for (const { name, value } of b.attributes) if (a.getAttribute(name) !== value) a.setAttribute(name, value);
  if (a.localName === "scritto-text") {
    a.update(b.textContent);
    return;
  }
  const from = [...a.childNodes], to = [...b.childNodes];
  to.forEach((node, i) => (i < from.length ? morph(from[i], node) : a.append(document.importNode(node, true))));
  from.slice(to.length).forEach((node) => node.remove());
}

let latest = 0;
async function go(url, push) {
  const id = ++latest;
  document.documentElement.toggleAttribute("data-loading", true);
  try {
    const res = await fetch(url, { redirect: "manual", headers: { Accept: "text/html" } });
    if (!res.ok) throw new Error(res.statusText); // also a redirect to sign in
    const doc = new DOMParser().parseFromString(await res.text(), "text/html");
    const next = doc.querySelector("main");
    if (!next) throw new Error("no dashboard");
    if (id !== latest) return;
    if (push && url !== location.href) history.pushState(null, "", url);
    document.title = doc.title;
    morph(document.querySelector("main"), next);
    seed(document); // values that arrived in new elements
  } catch {
    location.assign(url);
  } finally {
    if (id === latest) document.documentElement.toggleAttribute("data-loading", false);
  }
}

seed(document);
document.addEventListener("click", (e) => {
  const a = e.target.closest("header a[href]");
  if (!a || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  go(a.href, true);
});
addEventListener("popstate", () => go(location.href, false));
