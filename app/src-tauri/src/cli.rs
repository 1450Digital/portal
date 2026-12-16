//! The portal CLI that ships inside the app bundle (Contents/MacOS/portal).
//! The app puts it on the PATH, starts the daemon with it, and restarts a
//! daemon it started once an app update has replaced the binary.

use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::OnceLock;
use std::time::{Duration, Instant};

use serde_json::{json, Value};

use crate::daemon;

/// The bundled CLI, when this is the packaged app (not `tauri dev`).
pub fn bundled() -> Option<PathBuf> {
    let exe = std::env::current_exe().ok()?.canonicalize().ok()?;
    if !exe.to_string_lossy().contains(".app/Contents/MacOS/") {
        return None;
    }
    let cli = exe.parent()?.join("portal");
    cli.is_file().then_some(cli)
}

fn user_home() -> Option<PathBuf> {
    std::env::var_os("HOME").map(PathBuf::from)
}

/// ~/.local/bin/portal, the same place the install script uses.
fn link_path() -> Option<PathBuf> {
    Some(user_home()?.join(".local").join("bin").join("portal"))
}

/// Links ~/.local/bin/portal to the bundled CLI. A portal the install script
/// put there (a real file) or a link somewhere else is left alone; a link to
/// a Portal.app (this one, or one since moved) is pointed here.
pub fn link() {
    let (Some(src), Some(dst)) = (bundled(), link_path()) else {
        return;
    };
    match std::fs::symlink_metadata(&dst) {
        Err(_) => {}
        Ok(m) if m.file_type().is_symlink() => match std::fs::read_link(&dst) {
            Ok(cur) if cur == src => return,
            Ok(cur) if cur.to_string_lossy().contains(".app/Contents/MacOS/") => {
                let _ = std::fs::remove_file(&dst);
            }
            _ => return,
        },
        Ok(_) => return,
    }
    if let Some(dir) = dst.parent() {
        let _ = std::fs::create_dir_all(dir);
    }
    let _ = std::os::unix::fs::symlink(&src, &dst);
}

/// The PATH a terminal gets, which isn't the app's (apps launched from the
/// Finder get a minimal one). Read once from the user's login shell.
fn shell_path() -> &'static str {
    static P: OnceLock<String> = OnceLock::new();
    P.get_or_init(|| {
        let shell = std::env::var("SHELL").unwrap_or_else(|_| "/bin/zsh".into());
        let Ok(mut child) = Command::new(shell)
            .args(["-ilc", "printf '\\n__PORTAL_PATH=%s\\n' \"$PATH\""])
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
        else {
            return String::new();
        };
        let start = Instant::now();
        loop {
            match child.try_wait() {
                Ok(Some(_)) => break,
                Ok(None) if start.elapsed() < Duration::from_secs(3) => {
                    std::thread::sleep(Duration::from_millis(50))
                }
                _ => {
                    let _ = child.kill();
                    let _ = child.wait();
                    return String::new();
                }
            }
        }
        let mut out = String::new();
        if let Some(mut s) = child.stdout.take() {
            use std::io::Read;
            let _ = s.read_to_string(&mut out);
        }
        out.lines()
            .find_map(|l| l.strip_prefix("__PORTAL_PATH="))
            .unwrap_or("")
            .to_string()
    })
}

/// How to type portal in a terminal: `portal` when it's on the PATH there,
/// else the full path of the link.
fn command() -> String {
    let on_path = |dir: &Path| shell_path().split(':').any(|p| Path::new(p) == dir);
    match link_path() {
        Some(l) if l.exists() && !l.parent().is_some_and(on_path) => {
            let s = l.to_string_lossy().into_owned();
            match user_home() {
                Some(h) => s.replacen(&*h.to_string_lossy(), "~", 1),
                None => s,
            }
        }
        _ => "portal".into(),
    }
}

/// Whether this machine is on an account (`portal login` or `join` done).
fn logged_in() -> bool {
    let Some(cfg) = daemon::home_dir().map(|h| h.join("config.json")) else {
        return false;
    };
    std::fs::read(cfg)
        .ok()
        .and_then(|b| serde_json::from_slice::<Value>(&b).ok())
        .is_some_and(|c| {
            c["approved"].as_bool() == Some(true)
                && c["account_id"].as_str().is_some_and(|a| !a.is_empty())
        })
}

/// What the "not running" screen needs to say.
pub fn setup() -> Value {
    json!({
        "bundled": bundled().is_some(),
        "command": command(),
        "logged_in": logged_in(),
    })
}

fn run(args: &[&str]) -> Result<String, String> {
    let cli = bundled().ok_or("this build of the app has no portal CLI inside")?;
    let out = Command::new(cli)
        .args(args)
        .stdin(Stdio::null())
        .output()
        .map_err(|e| e.to_string())?;
    if out.status.success() {
        return Ok(String::from_utf8_lossy(&out.stdout).trim().to_string());
    }
    let err = String::from_utf8_lossy(&out.stderr);
    let err = err.trim().trim_start_matches("portal: ");
    Err(if err.is_empty() {
        format!("portal {} failed", args.join(" "))
    } else {
        err.to_string()
    })
}

/// Installs and starts the daemon service with the bundled CLI.
pub fn start_daemon() -> Result<String, String> {
    run(&["daemon", "install"])
}

/// After an app update the daemon it started still runs the old binary
/// (still open, though the file was replaced): restart it on the new one.
pub fn restart_stale_daemon() {
    let Some(cli) = bundled() else { return };
    let Ok(status) = daemon::call("GET", "/v1/status", None, Duration::from_secs(3)) else {
        return;
    };
    let Ok(v) = run(&["version"]) else { return };
    if stale(&status, &cli, &v) {
        let _ = start_daemon();
    }
}

/// Whether the daemon runs from this app's CLI, but another version of it.
/// version is what `portal version` prints.
fn stale(status: &Value, cli: &Path, version: &str) -> bool {
    let ours = status["exe"].as_str().is_some_and(|e| Path::new(e) == cli);
    let bundled = version.split_whitespace().nth(1).unwrap_or("");
    ours && !bundled.is_empty() && status["version"].as_str() != Some(bundled)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_our_own_old_daemon_is_stale() {
        let cli = Path::new("/Applications/Portal.app/Contents/MacOS/portal");
        let daemon = |exe: &str, version: &str| json!({ "exe": exe, "version": version });
        let now = "portal v0.1.0-alpha.10 (abc1234, built 2026-12-16T00:00:00Z)";
        let ours = cli.to_str().unwrap();
        assert!(stale(&daemon(ours, "v0.1.0-alpha.9"), cli, now));
        assert!(!stale(&daemon(ours, "v0.1.0-alpha.10"), cli, now));
        // One the install script or another copy of the app put there.
        let other = "/Users/mo/.local/bin/portal";
        assert!(!stale(&daemon(other, "v0.1.0-alpha.9"), cli, now));
        assert!(!stale(&daemon(ours, "v0.1.0-alpha.9"), cli, ""));
    }
}
