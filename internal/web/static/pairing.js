// Follows a Pairing on the page that shows its QR code: counts down the time
// left to scan it, and asks the server every 2 seconds whether the phone has
// paired, until it has or the code has expired. Without this script, the
// page's link to the list of Devices does the same job by hand.
"use strict";

(function () {
  const box = document.getElementById("pairing");
  if (!box) return;
  const stateURL = box.dataset.stateUrl;
  const qr = box.querySelector("svg");
  const status = box.querySelector(".state");
  let remaining = Number(box.dataset.remaining);
  let done = false;

  function show(text, state) {
    status.textContent = text;
    if (state) status.classList.add(state);
  }

  function finish(text, state) {
    done = true;
    if (qr) qr.setAttribute("hidden", "");
    show(text, state);
  }

  function tick() {
    if (done) return;
    if (remaining <= 0) {
      finish("Expiré. Ce QR code ne peut plus servir : appairez de nouveau pour en afficher un autre.", "expired");
      return;
    }
    const minutes = Math.floor(remaining / 60);
    const seconds = String(remaining % 60).padStart(2, "0");
    show("En attente du téléphone… Expire dans " + minutes + ":" + seconds + ".");
    remaining--;
  }

  async function poll() {
    if (done) return;
    try {
      const response = await fetch(stateURL, { redirect: "manual", cache: "no-store" });
      if (response.ok) {
        const body = await response.json();
        if (body.state === "paired") {
          finish("Appairé. Le téléphone peut maintenant envoyer ses enregistrements.", "paired");
        } else if (body.state === "expired") {
          remaining = 0;
          tick();
        } else {
          remaining = body.remaining_seconds;
        }
      }
    } catch (e) {
      // The server is unreachable for now: try again at the next round.
    }
    if (!done) setTimeout(poll, 2000);
  }

  tick();
  setInterval(tick, 1000);
  setTimeout(poll, 2000);
})();
