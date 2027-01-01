# Remote access: reach Gubern from any network

Your phone reaches Gubern over the management API's TLS listener. At home that is the
computer's Wi-Fi address. To keep working **away from home** (mobile data, another Wi-Fi),
give the computer a second address the phone can always reach. A private VPN is the
simplest and safest way:

- **Tailscale.** Easiest. A free personal account, no router changes.
- **WireGuard.** Your own VPN, if you already run one.

Nothing here opens Gubern to the internet. The phone still pins the server's certificate,
so a VPN is only another road to the same, already-trusted door.

## How Gubern uses several addresses

- **Listeners.** `GUBERN_API_TLS_LISTEN` takes one address or several, separated by
  commas, for example `0.0.0.0:9443` (every interface, the simplest) or
  `192.168.1.20:9443,100.101.102.103:9443`. They all serve the same certificate, so the
  phone's pin covers all of them.
- **Addresses offered to the phone.** In order: the Wi-Fi/LAN address, then any VPN
  address on this machine (Tailscale's 100.64.0.0/10 range, and interfaces named
  `tailscale*`, `wg*`, `wireguard*` or `zerotier*`), then every entry of
  `GUBERN_PUBLIC_URL`. The pairing link lists them as `a=` alternates, and
  Settings → Devices in the dashboard shows them.
- **Failover on the phone.** The phone stores the alternates and refreshes them from
  `/api/status`, so a VPN you add after pairing is picked up without pairing again. When
  the current address can't be reached, the phone tries the next one within a few
  seconds and keeps using the one that answers.
- **GUBERN_PUBLIC_URL.** Its first entry is still what Telegram's webhook and the
  pairing link's main address use; the others are only alternates for devices.

## Tailscale (recommended)

1. Install Tailscale on the computer that runs Gubern, and sign in. This is your own
   free account.
2. Install the Tailscale app on the phone, and sign in to the **same** account.
3. Keep Gubern's TLS listener on every interface:

   ```
   GUBERN_API_TLS_LISTEN=0.0.0.0:9443
   ```

   Or name the two interfaces, for example
   `GUBERN_API_TLS_LISTEN=192.168.1.20:9443,100.101.102.103:9443`. Find the computer's
   Tailscale IP with `tailscale ip -4`.
4. Optional, so the address survives an IP change: add the MagicDNS name as an alternate:

   ```
   GUBERN_PUBLIC_URL=https://192.168.1.20:9443,https://my-pc.tailXXXX.ts.net:9443
   ```

5. Restart Gubern. Settings → Devices now lists the Tailscale address, marked
   **VPN (Tailscale)**.
6. On the phone, open Gubern once while on home Wi-Fi so it picks up the new address
   from `/api/status`, or pair it again.
7. Test it: turn Wi-Fi off on the phone (mobile data only, Tailscale on) and open the
   Inbox. It should load after a short pause while it switches address.

**Windows firewall.** Allow inbound TCP 9443 on the Tailscale interface, as you did for
Wi-Fi:

```
New-NetFirewallRule -DisplayName "Gubern TLS 9443" -Direction Inbound -Protocol TCP -LocalPort 9443 -Action Allow
```

## WireGuard

1. Give the computer a WireGuard address, for example `10.8.0.2`, on an interface whose
   name starts with `wg`, so Gubern recognises it as a VPN.
2. Set `GUBERN_API_TLS_LISTEN=0.0.0.0:9443`, or include `10.8.0.2:9443`.
3. If the interface has another name, add the address explicitly:
   `GUBERN_PUBLIC_URL=https://192.168.1.20:9443,https://10.8.0.2:9443`.
4. Connect the phone's WireGuard app, then open Gubern on home Wi-Fi once, or pair again.

## What not to do

- Don't forward port 9443 on your router to the internet. A VPN gives the same reach
  without exposing the server to everyone. If you must expose it, put a real
  certificate and a reverse proxy in front of it, and keep the API keys short-lived.
- Don't set `GUBERN_API_LISTEN` (plain HTTP) to anything but loopback. Remote devices
  must use the TLS listener.

## Troubleshooting

| Symptom | Check |
|---|---|
| The phone works at home, but not on mobile data | Is Tailscale or WireGuard on, on the phone? Does Devices list a VPN address? Open Gubern once at home to refresh the addresses. |
| Devices shows only one address | There's no VPN interface on the computer, or the TLS listener is bound to the LAN IP only. Use `0.0.0.0:9443` or add the VPN IP. |
| "Can't check right now" for a while after leaving home | The phone waits about 6 seconds before trying the next address. Pull to refresh. |
| Pairing refused: "certificate doesn't match" | Every address must be this Gubern's TLS listener; a different service on the VPN address won't match the pin. |
