// Shows the times of the pages in the browser's time zone, sends the
// browser's offset from UTC with the days of the list's filter, and keeps the
// list of Recordings up to date: every 5 seconds while the tab is visible, it
// reads the same address again, filters and page included, and puts the table
// it gets in place of the one shown. Without this script, the times stay in
// UTC, the days of the filter are taken in UTC, and the list is complete but
// does not change by itself.
"use strict";

(function () {
  const format = new Intl.DateTimeFormat("fr-FR", {
    day: "numeric", month: "long", year: "numeric", hour: "2-digit", minute: "2-digit",
  });

  function localTimes(root) {
    for (const el of root.querySelectorAll("time[datetime]")) {
      const date = new Date(el.getAttribute("datetime"));
      if (isNaN(date)) continue;
      el.textContent = format.format(date);
      el.title = el.getAttribute("datetime").replace("T", " ").replace("Z", " UTC");
    }
  }
  localTimes(document);

  // The days of the period are those of the browser: tell the server how far
  // from UTC they are.
  const filters = document.getElementById("filters");
  if (filters) {
    filters.addEventListener("submit", function () {
      for (const old of filters.querySelectorAll('input[name="decalage"]')) old.remove();
      const day = filters.elements.du.value || filters.elements.au.value;
      if (!day) return;
      const offset = document.createElement("input");
      offset.type = "hidden";
      offset.name = "decalage";
      offset.value = String(-new Date(day + "T12:00:00").getTimezoneOffset());
      filters.appendChild(offset);
    });
  }

  const list = document.getElementById("recordings");
  if (!list) return;
  let timer = null;
  let busy = false;

  async function refresh() {
    timer = null;
    if (busy || document.visibilityState !== "visible") return;
    busy = true;
    try {
      const response = await fetch(location.href, {
        headers: { "Acar-Partial": "1" }, cache: "no-store", redirect: "manual",
      });
      if (response.type === "opaqueredirect") return; // logged out: stop, the next visit says so
      if (response.ok) {
        list.innerHTML = await response.text();
        localTimes(list);
      }
    } catch (e) {
      // The server is unreachable for now: try again at the next round.
    }
    busy = false;
    schedule();
  }

  function schedule() {
    if (timer === null && !busy && document.visibilityState === "visible") timer = setTimeout(refresh, 5000);
  }

  document.addEventListener("visibilitychange", function () {
    if (document.visibilityState === "visible" && timer === null && !busy) refresh();
  });
  schedule();
})();
