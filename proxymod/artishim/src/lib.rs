//! Minimal arti embedding for ARTEX: bootstrap a Tor client and serve SOCKS5
//! CONNECT on a loopback port. The Go side treats the port as an ordinary
//! SOCKS5 proxy, so the topology code does not care that Tor is in-process.
//!
//! `artex_arti_start` may be given an outbound SOCKS proxy: arti then sends its
//! Tor channel connections through it, which is how "mihomo multi-hop → Tor" is
//! expressed without a second process.

use std::ffi::CStr;
use std::net::SocketAddr;
use std::os::raw::{c_char, c_int};
use std::sync::{Arc, OnceLock};

use arti_client::config::TorClientConfigBuilder;
use arti_client::{TorClient, TorClientConfig};
use async_std::io::prelude::*;
use async_std::net::{TcpListener, TcpStream};
use async_std::task;
use futures::future::FutureExt;
use tor_rtcompat::PreferredRuntime;

static CLIENT: OnceLock<Arc<TorClient<PreferredRuntime>>> = OnceLock::new();
/// Port the SOCKS listener already owns. A second start with the same port
/// reuses it: rebinding would fail with EADDRINUSE and look like a bootstrap
/// failure when the engine is in fact healthy.
static BOUND_PORT: std::sync::atomic::AtomicI32 = std::sync::atomic::AtomicI32::new(0);
/// Address the SOCKS listener bound, so a bind-scope change rebinds.
static BOUND_HOST: std::sync::Mutex<String> = std::sync::Mutex::new(String::new());
/// Last failure, readable from the Go side so the panel can show the reason.
static LAST_ERROR: std::sync::Mutex<Option<String>> = std::sync::Mutex::new(None);

/// Bootstraps Tor and starts the SOCKS5 listener. Returns 0 on success.
/// `state_dir` may be empty. `outbound_proxy` may be empty, or
/// `socks5://host:port`.
#[no_mangle]
pub extern "C" fn artex_arti_start(
    port: c_int,
    state_dir: *const c_char,
    outbound_proxy: *const c_char,
    listen_host: *const c_char,
) -> c_int {
    // rustls refuses to pick a provider implicitly; arti links rustls without
    // deciding for us, so choose ring once, before any TLS work.
    let _ = rustls::crypto::ring::default_provider().install_default();

    let dir = cstr(state_dir);
    let upstream = cstr(outbound_proxy);
    // Loopback unless the caller says otherwise: a panel in a container has to
    // listen on every interface for task containers to reach it.
    let host = cstr(listen_host).unwrap_or_else(|| "127.0.0.1".to_string());

    // Already serving on this port: nothing to do, and rebinding would fail.
    if CLIENT.get().is_some()
        && BOUND_PORT.load(std::sync::atomic::Ordering::SeqCst) == port
        && BOUND_HOST.lock().map(|h| *h == host).unwrap_or(false)
    {
        eprintln!("[arti] already listening on {port}");
        return 0;
    }

    let started = task::block_on(async move {
        let mut config = match dir {
            Some(d) => {
                let p = std::path::Path::new(&d);
                TorClientConfigBuilder::from_directories(p.join("state"), p.join("cache"))
                    .build()
                    .map_err(|e| e.to_string())?
            }
            None => TorClientConfig::default(),
        };
        // Tor's own channel connections go through the given proxy. This is the
        // patched arti-client setter (see third_party/).
        if let Some(up) = upstream {
            config
                .set_channel_outbound_proxy_url(&up)
                .map_err(|e| format!("invalid outbound proxy {up}: {e}"))?;
            eprintln!("[arti] channels tunnel through {up}");
        }

        let client = TorClient::<PreferredRuntime>::create_bootstrapped(config)
            .await
            .map_err(|e| e.to_string())?;
        let _ = CLIENT.set(client);

        let listener = TcpListener::bind((host.as_str(), port as u16))
            .await
            .map_err(|e| format!("bind {host}:{port}: {e}"))?;
        BOUND_PORT.store(port, std::sync::atomic::Ordering::SeqCst);
        if let Ok(mut h) = BOUND_HOST.lock() {
            *h = host.clone();
        }
        task::spawn(async move {
            loop {
                match listener.accept().await {
                    Ok((sock, _)) => {
                        task::spawn(handle(sock));
                    }
                    Err(_) => task::sleep(std::time::Duration::from_millis(50)).await,
                }
            }
        });
        Ok::<(), String>(())
    });
    match started {
        Ok(()) => {
            if let Ok(mut slot) = LAST_ERROR.lock() {
                *slot = None;
            }
            0
        }
        Err(e) => {
            eprintln!("[arti] start failed: {e}");
            if let Ok(mut slot) = LAST_ERROR.lock() {
                *slot = Some(e);
            }
            1
        }
    }
}

fn cstr(p: *const c_char) -> Option<String> {
    if p.is_null() {
        return None;
    }
    unsafe { CStr::from_ptr(p) }
        .to_str()
        .ok()
        .filter(|s| !s.is_empty())
        .map(|s| s.to_string())
}

/// One SOCKS5 CONNECT session: no auth, IPv4/IPv6/domain destinations.
async fn handle(sock: TcpStream) {
    let mut sock = sock;
    let mut head = [0u8; 2];
    if sock.read_exact(&mut head).await.is_err() || head[0] != 5 {
        return;
    }
    let mut methods = vec![0u8; head[1] as usize];
    if sock.read_exact(&mut methods).await.is_err() {
        return;
    }
    if sock.write_all(&[5, 0]).await.is_err() {
        return;
    }

    let mut req = [0u8; 4];
    if sock.read_exact(&mut req).await.is_err() || req[0] != 5 || req[1] != 1 {
        return;
    }
    let host = match req[3] {
        1 => {
            let mut b = [0u8; 4];
            if sock.read_exact(&mut b).await.is_err() {
                return;
            }
            std::net::Ipv4Addr::from(b).to_string()
        }
        4 => {
            let mut b = [0u8; 16];
            if sock.read_exact(&mut b).await.is_err() {
                return;
            }
            std::net::Ipv6Addr::from(b).to_string()
        }
        3 => {
            let mut n = [0u8; 1];
            if sock.read_exact(&mut n).await.is_err() {
                return;
            }
            let mut b = vec![0u8; n[0] as usize];
            if sock.read_exact(&mut b).await.is_err() {
                return;
            }
            match String::from_utf8(b) {
                Ok(s) => s,
                Err(_) => return,
            }
        }
        _ => return,
    };
    let mut pb = [0u8; 2];
    if sock.read_exact(&mut pb).await.is_err() {
        return;
    }
    let port = u16::from_be_bytes(pb);

    let client = match CLIENT.get() {
        Some(c) => c.clone(),
        None => return,
    };
    let remote = match client.connect((host.as_str(), port)).await {
        Ok(s) => s,
        Err(_) => {
            let _ = sock.write_all(&[5, 5, 0, 1, 0, 0, 0, 0, 0, 0]).await;
            return;
        }
    };
    if sock
        .write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0])
        .await
        .is_err()
    {
        return;
    }

    // The socket clones cheaply; DataStream does not, so it is split.
    let mut reader = sock.clone();
    let mut writer = sock;
    let (mut remote_r, mut remote_w) = futures::io::AsyncReadExt::split(remote);

    // Run both directions to completion. Dropping one early (select) closes the
    // stream under the other, which truncated every transfer after CONNECT.
    let up = pump(&mut reader, &mut remote_w);
    let down = pump(&mut remote_r, &mut writer);
    futures::future::join(up.boxed(), down.boxed()).await;
}

/// Copies r → w until EOF.
async fn pump<R, W>(r: &mut R, w: &mut W)
where
    R: async_std::io::Read + Unpin,
    W: async_std::io::Write + Unpin,
{
    let mut buf = vec![0u8; 16 * 1024];
    loop {
        match r.read(&mut buf).await {
            Ok(0) | Err(_) => break,
            Ok(n) => {
                if w.write_all(&buf[..n]).await.is_err() {
                    break;
                }
                if w.flush().await.is_err() {
                    break;
                }
            }
        }
    }
    let _ = w.flush().await;
}

/// Reports whether a bootstrap has completed.
#[no_mangle]
pub extern "C" fn artex_arti_ready() -> c_int {
    if CLIENT.get().is_some() {
        1
    } else {
        0
    }
}

/// Reports whether an address is loopback; used by tests of the Go binding.
#[no_mangle]
pub extern "C" fn artex_arti_addr_is_loopback(addr: *const c_char) -> c_int {
    match cstr(addr).and_then(|s| s.parse::<SocketAddr>().ok()) {
        Some(a) => a.ip().is_loopback() as c_int,
        None => 0,
    }
}
/// Returns the last start failure as a NUL-terminated string, or NULL.
#[no_mangle]
pub extern "C" fn artex_arti_last_error() -> *const c_char {
    use std::sync::OnceLock;
    static BUF: OnceLock<std::sync::Mutex<std::ffi::CString>> = OnceLock::new();
    let msg = match LAST_ERROR.lock() {
        Ok(g) => g.clone(),
        Err(_) => None,
    };
    let text = msg.unwrap_or_default();
    let slot = BUF.get_or_init(|| std::sync::Mutex::new(std::ffi::CString::new("").unwrap()));
    match slot.lock() {
        Ok(mut c) => match std::ffi::CString::new(text) {
            Ok(v) => {
                *c = v;
                c.as_ptr()
            }
            Err(_) => std::ptr::null(),
        },
        Err(_) => std::ptr::null(),
    }
}
