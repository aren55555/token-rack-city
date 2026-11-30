// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel
//
// Everything works without this script except passkeys, which need it. It
// also tells the server the viewer's time zone, for daily and hourly
// charts.
"use strict";

(function () {
  // Time zone: store it for the server; reload once if this page was drawn
  // in another zone.
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
  if (tz) {
    document.cookie = "tz=" + encodeURIComponent(tz) + "; path=/; max-age=31536000; samesite=lax";
    const drawn = document.body.dataset.tz;
    if (drawn && drawn !== tz && !sessionStorage.getItem("trc-tz-reloaded")) {
      sessionStorage.setItem("trc-tz-reloaded", "1");
      location.reload();
      return;
    }
  }

  const b64 = {
    decode(s) {
      s = s.replace(/-/g, "+").replace(/_/g, "/");
      const bin = atob(s + "===".slice((s.length + 3) % 4));
      return Uint8Array.from(bin, (c) => c.charCodeAt(0)).buffer;
    },
    encode(buf) {
      let bin = "";
      for (const b of new Uint8Array(buf)) bin += String.fromCharCode(b);
      return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
    },
  };

  async function post(url, body) {
    const resp = await fetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: body ? JSON.stringify(body) : "{}",
      credentials: "same-origin",
    });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new Error(data.error || resp.statusText);
    return data;
  }

  function showError(err) {
    const el = document.getElementById("passkey-error");
    if (!el) return;
    if (err && err.name === "NotAllowedError") {
      el.textContent = "Cancelled, or the passkey wasn't available. Try again.";
    } else if (err && err.name === "InvalidStateError") {
      el.textContent = "This device already has a passkey for this board.";
    } else {
      el.textContent = (err && err.message) || "Something went wrong.";
    }
    el.hidden = false;
  }

  function supported() {
    if (window.PublicKeyCredential) return true;
    showError(new Error("This browser doesn't support passkeys."));
    return false;
  }

  async function register(button) {
    const next = button.dataset.next || "/";
    const opts = await post("/passkey/begin?next=" + encodeURIComponent(next));
    const pk = opts.publicKey;
    pk.challenge = b64.decode(pk.challenge);
    pk.user.id = b64.decode(pk.user.id);
    for (const c of pk.excludeCredentials || []) c.id = b64.decode(c.id);
    const cred = await navigator.credentials.create({ publicKey: pk });
    const r = cred.response;
    const done = await post("/passkey/finish", {
      id: cred.id,
      rawId: b64.encode(cred.rawId),
      type: cred.type,
      response: {
        clientDataJSON: b64.encode(r.clientDataJSON),
        attestationObject: b64.encode(r.attestationObject),
        transports: r.getTransports ? r.getTransports() : [],
      },
      clientExtensionResults: cred.getClientExtensionResults(),
    });
    location.assign(done.next || next);
  }

  async function signIn(button) {
    const next = button.dataset.next || "/";
    const opts = await post("/signin/passkey/begin?next=" + encodeURIComponent(next));
    const pk = opts.publicKey;
    pk.challenge = b64.decode(pk.challenge);
    for (const c of pk.allowCredentials || []) c.id = b64.decode(c.id);
    const cred = await navigator.credentials.get({ publicKey: pk, mediation: opts.mediation || undefined });
    const r = cred.response;
    const done = await post("/signin/passkey/finish", {
      id: cred.id,
      rawId: b64.encode(cred.rawId),
      type: cred.type,
      response: {
        clientDataJSON: b64.encode(r.clientDataJSON),
        authenticatorData: b64.encode(r.authenticatorData),
        signature: b64.encode(r.signature),
        userHandle: r.userHandle ? b64.encode(r.userHandle) : null,
      },
      clientExtensionResults: cred.getClientExtensionResults(),
    });
    location.assign(done.next || next);
  }

  for (const [id, fn] of [["passkey-add", register], ["passkey-signin", signIn]]) {
    const button = document.getElementById(id);
    if (!button) continue;
    button.addEventListener("click", async () => {
      if (!supported()) return;
      button.disabled = true;
      document.getElementById("passkey-error").hidden = true;
      try {
        await fn(button);
      } catch (err) {
        showError(err);
        button.disabled = false;
      }
    });
  }
})();
