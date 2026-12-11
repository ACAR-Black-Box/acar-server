// Copies a link shown once to the clipboard, with the button next to it.
// Without this script, the link can still be selected and copied by hand.
"use strict";

(function () {
  const button = document.getElementById("copy");
  if (!button) return;
  const target = document.getElementById(button.dataset.target);
  const status = document.getElementById("copied");
  button.addEventListener("click", async function () {
    try {
      await navigator.clipboard.writeText(target.textContent);
      status.textContent = "Copié.";
    } catch (e) {
      const range = document.createRange();
      range.selectNodeContents(target);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      status.textContent = "Sélectionné : copiez-le avec Ctrl+C (⌘C sur Mac).";
    }
  });
})();
