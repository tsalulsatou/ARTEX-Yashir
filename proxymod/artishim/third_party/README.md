# Patched upstream crates

Both crates are the released `0.49.0` sources with one small change each, wired
in through `[patch.crates-io]` in `../Cargo.toml`.

## Why

arti decides the proxy for its *own* Tor connections (channels) from
`TorClientConfig.channel.outbound_proxy`. Upstream keeps that field `pub(crate)`
and exposes it only through a config file, so an embedder cannot express "Tor
over my tunnel" at all — only "my tunnel over Tor".

The topology ARTEX needs is the other direction: run mihomo's node chain first,
then send Tor's channels through it, so the traffic path is
`client → arti → (channels via mihomo → node A → node B) → Tor → target`.

## The patches

| Crate | File | Change |
| --- | --- | --- |
| `tor-chanmgr` | `src/config.rs` | `ChannelConfig::set_outbound_proxy` — a setter for the private field |
| `arti-client` | `src/config.rs` | `TorClientConfig::set_channel_outbound_proxy_url` — parses `socks5://` or `http://` and applies it |

Nothing else is modified, so upstream behaviour is unchanged when the setter is
not called.

## Maintenance

These are copies, not submodules: a `cargo update` that bumps `arti-client`
past `0.49.x` will fail to apply the patch (version mismatch) rather than
silently using the unpatched crate. When that happens, re-copy the two crates
and re-apply the two hunks above.
