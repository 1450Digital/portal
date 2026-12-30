//! The portal CLI that ships inside the app bundle (Contents/MacOS/portal).
//! The app puts it on the PATH, starts the daemon with it, and restarts a
//! daemon it started once an app update has replaced the binary.

use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdout, Command, Stdio};
use std::sync::{Mutex, OnceLock};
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

fn portal(args: &[&str]) -> Result<Command, String> {
    let cli = bundled().ok_or("this build of the app has no portal CLI inside")?;
    let mut c = Command::new(cli);
    c.args(args).stdin(Stdio::null());
    Ok(c)
}

fn run(args: &[&str]) -> Result<String, String> {
    output(portal(args)?)
}

fn output(mut c: Command) -> Result<String, String> {
    let out = c.output().map_err(|e| e.to_string())?;
    if out.status.success() {
        return Ok(String::from_utf8_lossy(&out.stdout).trim().to_string());
    }
    Err(failure(&String::from_utf8_lossy(&out.stderr)))
}

/// What the CLI said went wrong.
fn failure(stderr: &str) -> String {
    match stderr.trim().trim_start_matches("portal: ") {
        "" => "portal stopped without saying why".into(),
        e => e.to_string(),
    }
}

fn json_line(s: &str) -> Result<Value, String> {
    serde_json::from_str(s.trim()).map_err(|_| "portal gave an answer the app can't read".into())
}

/// `--flag=value`, so that what someone typed is never read as a flag.
fn setup_args(cmd: &str, relay: &str, name: &str) -> Vec<String> {
    let mut a = vec![cmd.into(), "--json".into(), format!("--relay={relay}")];
    if !name.is_empty() {
        a.push(format!("--name={name}"));
    }
    a
}

fn setup_command(cmd: &str, relay: &str, name: &str) -> Result<Command, String> {
    let args = setup_args(cmd, relay, name);
    portal(&args.iter().map(String::as_str).collect::<Vec<_>>())
}

/// Makes an account with this machine as its first. The answer holds the
/// recovery kit, which is shown once and kept nowhere. The token goes in the
/// environment: arguments are there for every process to read.
pub fn create_account(relay: &str, token: &str, name: &str) -> Result<Value, String> {
    let mut c = setup_command("login", relay, name)?;
    c.env("PORTAL_REGISTRATION_TOKEN", token);
    json_line(&output(c)?)
}

/// A new recovery kit, for an account whose first one was never saved.
pub fn new_kit() -> Result<Value, String> {
    json_line(&run(&["recovery-kit", "new", "--json"])?)
}

/// A `portal join` that waits for another machine to approve this one.
struct Joining {
    child: Child,
    /// The rest of what it prints, until join_wait reads it.
    out: Option<std::io::BufReader<ChildStdout>>,
}

static JOINING: Mutex<Option<Joining>> = Mutex::new(None);

fn joining() -> std::sync::MutexGuard<'static, Option<Joining>> {
    JOINING.lock().unwrap_or_else(|e| e.into_inner())
}

/// Takes the join with this process ID: another may have replaced it.
fn take_join(id: u32) -> Option<Child> {
    joining().take_if(|j| j.child.id() == id).map(|j| j.child)
}

/// Starts joining an account, and returns the code to enter on a machine
/// that is on it. One at a time: an earlier one is dropped.
pub fn join_start(relay: &str, name: &str) -> Result<Value, String> {
    join_cancel();
    let mut c = setup_command("join", relay, name)?;
    begin_join(&mut c)
}

fn begin_join(c: &mut Command) -> Result<Value, String> {
    use std::io::BufRead;
    let mut child = c
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| e.to_string())?;
    let mut out = std::io::BufReader::new(child.stdout.take().ok_or("no output")?);
    let mut line = String::new();
    let _ = out.read_line(&mut line);
    if line.is_empty() {
        return Err(end(child).err().unwrap_or_else(|| failure("")));
    }
    let code = match json_line(&line) {
        Ok(v) => v,
        Err(e) => {
            let _ = child.kill();
            let _ = child.wait();
            return Err(e);
        }
    };
    *joining() = Some(Joining {
        child,
        out: Some(out),
    });
    Ok(code)
}

fn end(child: Child) -> Result<(), String> {
    let out = child.wait_with_output().map_err(|e| e.to_string())?;
    if out.status.success() {
        return Ok(());
    }
    Err(failure(&String::from_utf8_lossy(&out.stderr)))
}

/// Waits until the other machine answered, or join_cancel.
pub fn join_wait() -> Result<Value, String> {
    use std::io::BufRead;
    let (id, mut out) = joining()
        .as_mut()
        .and_then(|j| Some((j.child.id(), j.out.take()?)))
        .ok_or("cancelled")?;
    let mut line = String::new();
    // Not holding the child: join_cancel ends this by stopping it.
    let _ = out.read_line(&mut line);
    if !line.is_empty() {
        let joined = json_line(&line);
        if let Some(c) = take_join(id) {
            end(c)?;
        }
        return joined;
    }
    let child = take_join(id).ok_or("cancelled")?;
    Err(end(child).err().unwrap_or_else(|| failure("")))
}

pub fn join_cancel() {
    // Taken in a statement of its own, so the lock isn't held for the wait.
    let j = joining().take();
    if let Some(mut j) = j {
        let _ = j.child.kill();
        let _ = j.child.wait();
    }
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
    fn what_is_typed_is_never_a_flag() {
        assert_eq!(
            setup_args("login", "--open", "--account=x"),
            ["login", "--json", "--relay=--open", "--name=--account=x"]
        );
        assert_eq!(setup_args("join", "https://r", "").len(), 3);
    }

    /// The code first, then the answer; and a cancel ends the wait.
    #[test]
    fn joining_waits_and_can_be_cancelled() {
        let sh = |s: &str| {
            let mut c = Command::new("/bin/sh");
            c.args(["-c", s]);
            c
        };
        let code = r#"echo '{"code":"7-guitar-ocean"}'; "#;
        let v = begin_join(&mut sh(&format!(r#"{code} echo '{{"machine":"mac"}}'"#))).unwrap();
        assert_eq!(v["code"], "7-guitar-ocean");
        assert_eq!(join_wait().unwrap()["machine"], "mac");

        begin_join(&mut sh(&format!(
            "{code} echo 'portal: declined' >&2; exit 1"
        )))
        .unwrap();
        assert_eq!(join_wait().unwrap_err(), "declined");

        let e = begin_join(&mut sh("echo 'portal: no relay there' >&2; exit 1")).unwrap_err();
        assert_eq!(e, "no relay there");

        begin_join(&mut sh(&format!("{code} exec sleep 30"))).unwrap();
        let start = Instant::now();
        let waiting = std::thread::spawn(join_wait);
        std::thread::sleep(Duration::from_millis(100));
        join_cancel();
        assert_eq!(waiting.join().unwrap().unwrap_err(), "cancelled");
        assert!(start.elapsed() < Duration::from_secs(5));
    }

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
