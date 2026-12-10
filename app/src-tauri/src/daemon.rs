//! A minimal HTTP/1.0 client for the portal daemon's LocalAPI, which listens
//! on a unix socket only this user can open. Mirrors home.SocketPath in Go.

use std::io::{Read, Write};
use std::os::unix::net::UnixStream;
use std::path::PathBuf;
use std::time::Duration;

use sha2::{Digest, Sha256};

/// The portal home: $PORTAL_HOME, else $XDG_CONFIG_HOME/portal, else
/// ~/.config/portal (the CLI's rule).
pub fn home_dir() -> Option<PathBuf> {
    if let Some(d) = std::env::var_os("PORTAL_HOME").filter(|d| !d.is_empty()) {
        let p = PathBuf::from(d);
        return Some(if p.is_absolute() {
            p
        } else {
            std::env::current_dir().ok()?.join(p)
        });
    }
    if let Some(x) = std::env::var_os("XDG_CONFIG_HOME").filter(|d| !d.is_empty()) {
        return Some(PathBuf::from(x).join("portal"));
    }
    Some(
        PathBuf::from(std::env::var_os("HOME")?)
            .join(".config")
            .join("portal"),
    )
}

/// Where the daemon listens. Unix socket paths are short (104 bytes on
/// macOS), so long homes fall back to a hashed directory under $TMPDIR.
pub fn socket_path() -> Option<PathBuf> {
    let dir = home_dir()?;
    let p = dir.join("daemon.sock");
    if p.as_os_str().len() < 100 {
        return Some(p);
    }
    let sum = Sha256::digest(dir.as_os_str().as_encoded_bytes());
    let tag: String = sum[..6].iter().map(|b| format!("{b:02x}")).collect();
    let tmp = std::env::var_os("TMPDIR")
        .filter(|d| !d.is_empty())
        .map(PathBuf::from)
        .unwrap_or_else(|| "/tmp".into());
    Some(tmp.join(format!("portal-{tag}")).join("d.sock"))
}

#[derive(Debug)]
pub enum Error {
    /// No daemon is listening.
    NotRunning,
    /// The daemon answered with an error.
    Api(String),
    Io(String),
}

impl std::fmt::Display for Error {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Error::NotRunning => write!(f, "daemon not running"),
            Error::Api(m) | Error::Io(m) => write!(f, "{m}"),
        }
    }
}

/// Sends one request and returns the JSON body (Null if empty).
pub fn call(
    method: &str,
    path: &str,
    body: Option<&str>,
    timeout: Duration,
) -> Result<serde_json::Value, Error> {
    if !matches!(method, "GET" | "POST")
        || !path.starts_with("/v1/")
        || path.contains(['\r', '\n', ' '])
    {
        return Err(Error::Io("bad request".into()));
    }
    let sock = socket_path().ok_or(Error::NotRunning)?;
    let mut s = UnixStream::connect(&sock).map_err(|_| Error::NotRunning)?;
    s.set_read_timeout(Some(timeout)).ok();
    s.set_write_timeout(Some(Duration::from_secs(5))).ok();
    let body = body.unwrap_or("");
    let req = format!(
        "{method} {path} HTTP/1.0\r\nHost: portal\r\nPortal-Client: desktop\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
        body.len()
    );
    s.write_all(req.as_bytes())
        .map_err(|e| Error::Io(e.to_string()))?;
    let mut raw = Vec::new();
    s.read_to_end(&mut raw)
        .map_err(|e| Error::Io(e.to_string()))?;
    let raw = String::from_utf8_lossy(&raw);
    let (head, body) = raw
        .split_once("\r\n\r\n")
        .ok_or_else(|| Error::Io("malformed response".into()))?;
    let status: u16 = head
        .split(' ')
        .nth(1)
        .and_then(|c| c.parse().ok())
        .unwrap_or(0);
    let json: serde_json::Value = if body.trim().is_empty() {
        serde_json::Value::Null
    } else {
        serde_json::from_str(body)
            .unwrap_or_else(|_| serde_json::Value::String(body.trim().to_string()))
    };
    if !(200..300).contains(&status) {
        let msg = json
            .get("error")
            .and_then(|e| e.as_str())
            .map(str::to_string)
            .unwrap_or_else(|| match &json {
                serde_json::Value::String(s) => s.clone(),
                _ => format!("daemon answered {status}"),
            });
        return Err(Error::Api(msg));
    }
    Ok(json)
}
