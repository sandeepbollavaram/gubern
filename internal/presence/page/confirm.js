// Gubern at-PC confirmation. Shows the exact operation the server holds and
// runs one WebAuthn ceremony when the person clicks. Everything shown is set
// with textContent; nothing from the server is ever parsed as HTML.
"use strict";

(function () {
  const $ = (id) => document.getElementById(id);
  const status = (text, kind) => {
    const el = $("status");
    el.textContent = text;
    el.className = kind || "";
  };

  // The request ID arrives in the fragment (never sent to a server); drop it
  // from the address bar and history once read.
  const id = decodeURIComponent((location.hash || "").slice(1));
  if (location.hash) history.replaceState(null, "", location.pathname);
  if (!/^[A-Za-z0-9_-]{8,64}$/.test(id)) {
    status("No confirmation request. Start the action in the Gubern dashboard.", "bad");
    return;
  }

  async function post(path, body) {
    const res = await fetch(path, {
      method: "POST",
      credentials: "omit",
      cache: "no-store",
      headers: { "Content-Type": "application/json", "X-Gubern-Presence": "1" },
      body: JSON.stringify(Object.assign({ id: id }, body || {})),
    });
    let data = null;
    try { data = await res.json(); } catch (_) { data = null; }
    if (!res.ok) {
      const err = new Error((data && data.error) || ("refused (" + res.status + ")"));
      err.status = res.status;
      throw err;
    }
    return data;
  }

  const b64u = {
    enc(buf) {
      const bytes = new Uint8Array(buf);
      let s = "";
      for (let i = 0; i < bytes.length; i++) s += String.fromCharCode(bytes[i]);
      return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
    },
    dec(str) {
      const s = str.replace(/-/g, "+").replace(/_/g, "/");
      const bin = atob(s + "===".slice((s.length + 3) % 4));
      const out = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
      return out.buffer;
    },
  };

  function requestOptions(pk) {
    if (window.PublicKeyCredential && PublicKeyCredential.parseRequestOptionsFromJSON) {
      return PublicKeyCredential.parseRequestOptionsFromJSON(pk);
    }
    const o = Object.assign({}, pk, { challenge: b64u.dec(pk.challenge) });
    if (pk.allowCredentials) o.allowCredentials = pk.allowCredentials.map((c) => Object.assign({}, c, { id: b64u.dec(c.id) }));
    return o;
  }

  function creationOptions(pk) {
    if (window.PublicKeyCredential && PublicKeyCredential.parseCreationOptionsFromJSON) {
      return PublicKeyCredential.parseCreationOptionsFromJSON(pk);
    }
    const o = Object.assign({}, pk, { challenge: b64u.dec(pk.challenge), user: Object.assign({}, pk.user, { id: b64u.dec(pk.user.id) }) });
    if (pk.excludeCredentials) o.excludeCredentials = pk.excludeCredentials.map((c) => Object.assign({}, c, { id: b64u.dec(c.id) }));
    return o;
  }

  function credentialJSON(cred) {
    if (typeof cred.toJSON === "function") return cred.toJSON();
    const r = cred.response;
    const out = {
      id: cred.id,
      rawId: b64u.enc(cred.rawId),
      type: cred.type,
      authenticatorAttachment: cred.authenticatorAttachment || undefined,
      clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
      response: { clientDataJSON: b64u.enc(r.clientDataJSON) },
    };
    if (r.attestationObject) {
      out.response.attestationObject = b64u.enc(r.attestationObject);
      if (r.getTransports) out.response.transports = r.getTransports();
    } else {
      out.response.authenticatorData = b64u.enc(r.authenticatorData);
      out.response.signature = b64u.enc(r.signature);
      if (r.userHandle) out.response.userHandle = b64u.enc(r.userHandle);
    }
    return out;
  }

  function describeError(e) {
    if (e && e.name === "NotAllowedError") return "Cancelled or timed out. Nothing was confirmed.";
    if (e && e.name === "InvalidStateError") return "This authenticator is already enrolled.";
    if (e && e.name === "NotSupportedError") return "This computer has no suitable authenticator (set up Windows Hello first).";
    if (e && e.name === "SecurityError") return "The browser refused: open this page as http://localhost.";
    return (e && e.message) || "Something went wrong.";
  }

  async function assert() {
    const begin = await post("/v1/assert/begin");
    const cred = await navigator.credentials.get({ publicKey: requestOptions(begin.publicKey) });
    await post("/v1/assert/finish", { credential: credentialJSON(cred) });
  }

  async function enroll(code) {
    let begin;
    try {
      begin = await post("/v1/enroll/begin", { code: code });
    } catch (e) {
      if (e.status !== 409) throw e;
      status("First confirm with an authenticator that's already enrolled.");
      await assert();
      begin = await post("/v1/enroll/begin", { code: code });
    }
    status("Now create the new credential.");
    const cred = await navigator.credentials.create({ publicKey: creationOptions(begin.publicKey) });
    return post("/v1/enroll/finish", { credential: credentialJSON(cred) });
  }

  function render(v) {
    const op = v.operation;
    $("op-summary").textContent = op.summary;
    $("op-kind").textContent = op.kind;
    $("op-target").textContent = op.target;
    $("op-reason").textContent = op.reason;
    $("op-owner").textContent = op.owner;
    $("op-hash").textContent = v.action_hash;
    $("op-expires").textContent = new Date(v.expires).toLocaleString();
    const params = $("op-params");
    params.replaceChildren();
    Object.keys(op.params || {}).sort().forEach((k) => {
      const li = document.createElement("li");
      li.textContent = k + ": " + op.params[k];
      params.appendChild(li);
    });
    if (!params.children.length) {
      const li = document.createElement("li");
      li.textContent = "none";
      params.appendChild(li);
    }
    const creds = $("op-creds");
    creds.replaceChildren();
    (v.credentials || []).forEach((c) => {
      const li = document.createElement("li");
      li.textContent = (c.label || "unnamed") + " (enrolled " + new Date(c.enrolled_at).toLocaleDateString() + ")";
      creds.appendChild(li);
    });
    if (!creds.children.length) {
      const li = document.createElement("li");
      li.textContent = "none enrolled yet";
      creds.appendChild(li);
    }
    $("assurance").textContent = v.assurance;
    const isEnroll = op.kind === "presence_enroll";
    $("enroll").hidden = !isEnroll;
    $("confirm").textContent = isEnroll ? "Enroll with Windows Hello" : "Confirm with Windows Hello";
    $("op").hidden = false;
    if (v.status !== "pending") {
      $("confirm").disabled = true;
      status(v.status === "enrolled" ? "Enrolled. You can close this tab." : "Confirmed. Return to the dashboard.", "ok");
    }
    return isEnroll;
  }

  let isEnroll = false;
  post("/v1/request")
    .then((v) => { isEnroll = render(v); })
    .catch((e) => status(describeError(e), "bad"));

  // The ceremony starts only from the person's click.
  $("confirm").addEventListener("click", async () => {
    const btn = $("confirm");
    btn.disabled = true;
    status("Waiting for Windows Hello...");
    try {
      if (isEnroll) {
        const code = $("code").value.trim();
        if (!code) throw new Error("Type the enrollment code first.");
        await enroll(code);
        status("Enrolled. You can close this tab.", "ok");
      } else {
        await assert();
        status("Confirmed. Return to the dashboard; it continues by itself.", "ok");
      }
    } catch (e) {
      status(describeError(e), "bad");
      btn.disabled = false;
    }
  });
})();
