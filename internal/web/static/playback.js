// Plays a Recording from its HLS playlist (ADR 0005): with hls.js where the
// browser has Media Source Extensions (or ManagedMediaSource, on iPhone), with
// the browser's own HLS otherwise. A Recording under way opens at the live
// edge, one whose end came at its start. The gaps are never hidden: the player
// jumps over them and a banner says so as it does, and a Segment the server
// finds altered while it plays is skipped the same way. Every 5 seconds while
// the tab is visible, the page reads the Recording's state: its reception, its
// duration, its gaps, and how many of the Segments missing when the page
// opened have arrived since, which only a reload shows (HLS does not let a
// published part of the playlist change).
"use strict";

(function () {
  const box = document.getElementById("player");
  if (!box) return;
  const media = box.querySelector("video, audio");
  const playlistURL = box.dataset.playlist;
  const stateURL = box.dataset.state;
  let live = box.hasAttribute("data-live");
  const banner = box.querySelector(".banner");
  const arrivedBox = box.querySelector(".arrived");
  const liveBox = box.querySelector(".live");
  const liveState = box.querySelector(".live-state");
  const toLive = box.querySelector(".to-live");
  const gapList = document.getElementById("gaps");
  let hls = null;

  // Gaps on the timeline, in seconds, as the page lists them.
  let gaps = [];
  function readGaps() {
    gaps = [];
    for (const a of gapList.querySelectorAll("a[data-start]")) {
      gaps.push({
        start: Number(a.dataset.start), end: Number(a.dataset.end),
        kind: a.parentElement.className, leading: a.hasAttribute("data-leading"),
      });
    }
  }
  readGaps();

  // The Segments missing as the page opened, and those found missing since,
  // as merged [first, last] ranges: the state says how many have arrived.
  let missing = [];
  function addMissing(first, last) {
    missing.push([first, last]);
    missing.sort(function (a, b) { return a[0] - b[0]; });
    const merged = [];
    for (const r of missing) {
      const prev = merged[merged.length - 1];
      if (prev && r[0] <= prev[1] + 1) prev[1] = Math.max(prev[1], r[1]);
      else merged.push([r[0], r[1]]);
    }
    missing = merged;
  }
  for (const part of (box.dataset.missing || "").split(",")) {
    if (!part) continue;
    const [first, last] = part.split("-");
    addMissing(Number(first), Number(last === undefined ? first : last));
  }
  function missingParam() {
    return missing.map(function (r) { return r[0] === r[1] ? String(r[0]) : r[0] + "-" + r[1]; }).join(",");
  }

  let bannerTimer = null;
  function showBanner(text) {
    banner.textContent = text;
    banner.hidden = false;
    clearTimeout(bannerTimer);
    bannerTimer = setTimeout(function () { banner.hidden = true; }, 5000);
  }

  function gapText(g) {
    const seconds = Math.max(1, Math.round(g.end - g.start));
    return "Trou de " + seconds + " s : " + (g.kind === "altered" ? "Segment altéré" : "Segments manquants");
  }

  // Jump over a gap as the playhead reaches it, saying so.
  let last = 0;
  media.addEventListener("timeupdate", function () {
    const t = media.currentTime;
    for (const g of gaps) {
      if (g.leading || g.end <= g.start || media.seeking) continue;
      const inside = t >= g.start - 0.05 && t < g.end - 0.05;
      const jumped = last < g.start && t >= g.end; // the player went over it on its own
      if (inside || jumped) {
        showBanner(gapText(g));
        if (inside) media.currentTime = g.end + 0.01;
        break;
      }
    }
    last = t;
    showLive();
  });
  media.addEventListener("seeked", function () { last = media.currentTime; });

  gapList.addEventListener("click", function (event) {
    const a = event.target.closest("a[data-start]");
    if (!a) return;
    event.preventDefault();
    media.currentTime = Math.max(0, Number(a.dataset.start) - 2);
    last = media.currentTime;
    media.play().catch(function () {});
  });

  function liveEdge() {
    if (hls && hls.liveSyncPosition) return hls.liveSyncPosition;
    if (media.seekable.length) return media.seekable.end(media.seekable.length - 1);
    return null;
  }

  function showLive() {
    if (!live) return;
    const edge = liveEdge();
    if (edge === null) return;
    const behind = edge - media.currentTime > 6;
    liveBox.hidden = false;
    liveState.textContent = behind ? "En différé" : "En direct";
    liveState.className = "live-state " + (behind ? "delayed" : "now");
    toLive.hidden = !behind;
  }
  toLive.addEventListener("click", function () {
    const edge = liveEdge();
    if (edge !== null) media.currentTime = edge;
    media.play().catch(function () {});
  });

  // A fragment the server refuses is a Segment found altered: mark it as a
  // gap, so hls.js does not ask again, and go on after it.
  const skipped = new Set();
  function onError(event, data) {
    const frag = data.frag;
    if (frag && (data.details === Hls.ErrorDetails.FRAG_LOAD_ERROR || data.details === Hls.ErrorDetails.FRAG_PARSING_ERROR)) {
      frag.gap = true;
      const after = frag.start + frag.duration + 0.01;
      if (!skipped.has(frag.sn)) {
        skipped.add(frag.sn);
        gaps.push({ start: frag.start, end: frag.start + frag.duration, kind: "altered", leading: false });
        showBanner("Trou de " + Math.max(1, Math.round(frag.duration)) + " s : Segment altéré");
      }
      if (data.fatal) {
        media.currentTime = after;
        hls.startLoad(after);
      }
      return;
    }
    if (!data.fatal) return;
    if (data.type === Hls.ErrorTypes.NETWORK_ERROR) {
      setTimeout(function () { hls.startLoad(); }, 2000);
    } else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) {
      hls.recoverMediaError();
    } else {
      showBanner("La lecture a échoué. Rechargez la page.");
    }
  }

  if (window.Hls && Hls.isSupported()) {
    hls = new Hls({
      enableWorker: false, // a worker would need blob: in the Content-Security-Policy
      startPosition: live ? -1 : 0,
      liveSyncDurationCount: 2,
      fragLoadPolicy: {
        default: {
          maxTimeToFirstByteMs: 10000,
          maxLoadTimeMs: 30000,
          timeoutRetry: { maxNumRetry: 2, retryDelayMs: 0, maxRetryDelayMs: 0 },
          errorRetry: { maxNumRetry: 0, retryDelayMs: 1000, maxRetryDelayMs: 8000 },
        },
      },
    });
    hls.on(Hls.Events.ERROR, onError);
    hls.loadSource(playlistURL);
    hls.attachMedia(media);
  } else if (media.canPlayType("application/vnd.apple.mpegurl")) {
    media.src = playlistURL;
    media.addEventListener("loadedmetadata", function () {
      const edge = liveEdge();
      if (live && edge !== null) media.currentTime = edge;
    }, { once: true });
  } else {
    showBanner("Ce navigateur ne sait pas lire les enregistrements : essayez une version récente de Firefox, Chrome, Edge ou Safari.");
    return;
  }

  function renderGaps(list) {
    gapList.textContent = "";
    for (const g of list) {
      const li = document.createElement("li");
      li.className = g.kind;
      const a = document.createElement("a");
      a.href = "#";
      a.dataset.start = g.start;
      a.dataset.end = g.end;
      if (g.leading) a.setAttribute("data-leading", "");
      a.textContent = g.label;
      li.appendChild(a);
      gapList.appendChild(li);
    }
    if (!list.length) {
      const li = document.createElement("li");
      li.className = "none";
      li.textContent = "Aucun : tout ce qui a été reçu se lit.";
      gapList.appendChild(li);
    }
  }

  let timer = null;
  let busy = false;
  async function poll() {
    timer = null;
    if (busy || document.visibilityState !== "visible") return;
    busy = true;
    try {
      const response = await fetch(stateURL + "?manquants=" + missingParam(), { cache: "no-store", redirect: "manual" });
      if (response.ok) {
        const state = await response.json();
        document.getElementById("duration").textContent = state.duration;
        document.getElementById("reception").textContent = state.reception;
        for (const g of state.gaps) {
          if (g.kind === "missing") addMissing(g.first, g.last);
        }
        renderGaps(state.gaps);
        readGaps();
        if (state.arrived > 0) {
          arrivedBox.textContent = "";
          arrivedBox.append(state.arrived === 1 ? "1 Segment manquant est arrivé : " : state.arrived + " Segments manquants sont arrivés : ");
          const reload = document.createElement("button");
          reload.type = "button";
          reload.className = "link";
          reload.textContent = "recharger";
          reload.addEventListener("click", function () { location.reload(); });
          arrivedBox.appendChild(reload);
          arrivedBox.hidden = false;
        }
        if (live && state.ended) {
          live = false;
          liveBox.hidden = false;
          toLive.hidden = true;
          liveState.className = "live-state";
          liveState.textContent = "Fin reçue (" + state.reception.split(", ").pop() + ") : rien de plus ne sera filmé.";
        }
      }
    } catch (e) {
      // The server is unreachable for now: try again at the next round.
    }
    busy = false;
    schedule();
  }
  function schedule() {
    if (timer === null && !busy && document.visibilityState === "visible") timer = setTimeout(poll, 5000);
  }
  document.addEventListener("visibilitychange", function () {
    if (document.visibilityState === "visible" && timer === null && !busy) poll();
  });
  schedule();
})();
