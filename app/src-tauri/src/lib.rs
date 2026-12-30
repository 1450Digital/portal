//! Portal desktop shell. The tray is the primary surface (like Tailscale);
//! the window is secondary and hides instead of quitting when closed. All
//! state comes from the portal daemon's LocalAPI, over its unix socket.

mod cli;
mod daemon;
mod updates;

use std::sync::{mpsc, OnceLock};
use std::time::Duration;

use serde_json::Value;
use tauri::{
    menu::{Menu, MenuItem, PredefinedMenuItem},
    tray::TrayIconBuilder,
    AppHandle, Emitter, Manager, WindowEvent,
};

fn show_main_window(app: &AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.show();
        let _ = window.unminimize();
        let _ = window.set_focus();
    }
}

/// The frontend's only way to the daemon. An action gets a long timeout:
/// pairing waits on a person at the other machine, and removing a machine or
/// a person makes a new key for every project they read.
#[tauri::command]
async fn daemon(method: String, path: String, body: Option<String>) -> Result<Value, String> {
    let timeout = if method != "GET" {
        Duration::from_secs(300)
    } else {
        Duration::from_secs(30)
    };
    tauri::async_runtime::spawn_blocking(move || {
        daemon::call(&method, &path, body.as_deref(), timeout)
    })
    .await
    .map_err(|e| e.to_string())?
    .map_err(|e| e.to_string())
}

/// What the app knows about setting this machine up: whether it carries the
/// CLI, how to type it, and whether the machine is on an account yet.
#[tauri::command]
async fn setup() -> Value {
    tauri::async_runtime::spawn_blocking(cli::setup)
        .await
        .unwrap_or(Value::Null)
}

/// The native "Choose a folder" panel, for adding a folder of projects to
/// the import scan. None if cancelled. Called from Rust so the web view
/// needs no dialog permission of its own.
#[tauri::command]
async fn pick_folder(app: AppHandle) -> Option<String> {
    use tauri_plugin_dialog::DialogExt;
    let home = std::env::var_os("HOME").map(std::path::PathBuf::from);
    tauri::async_runtime::spawn_blocking(move || {
        let mut d = app
            .dialog()
            .file()
            .set_title("Choose a folder with your projects");
        if let Some(h) = home {
            d = d.set_directory(h);
        }
        d.blocking_pick_folder()
            .and_then(|f| f.into_path().ok())
            .map(|p| p.to_string_lossy().into_owned())
    })
    .await
    .ok()
    .flatten()
}

/// Where app updates are: the release that waits, and an install under way.
/// Every change after that reaches the window as an "app-update" event.
#[tauri::command]
fn app_update() -> Value {
    updates::view()
}

/// Asks for the newest release of the app now.
#[tauri::command]
async fn check_app_update(app: AppHandle) -> Value {
    updates::check(&app).await
}

/// Installs the newest release of the app and relaunches.
#[tauri::command]
async fn install_app_update(app: AppHandle) -> Result<(), String> {
    updates::install(&app).await
}

/// Starts the daemon as a login service, with the CLI inside the app.
#[tauri::command]
async fn start_daemon() -> Result<String, String> {
    tauri::async_runtime::spawn_blocking(cli::start_daemon)
        .await
        .map_err(|e| e.to_string())?
}

async fn blocking<T: Send + 'static>(
    f: impl FnOnce() -> Result<T, String> + Send + 'static,
) -> Result<T, String> {
    tauri::async_runtime::spawn_blocking(f)
        .await
        .map_err(|e| e.to_string())?
}

/// Makes a Portal account with this machine as its first.
#[tauri::command]
async fn create_account(relay: String, token: String, name: String) -> Result<Value, String> {
    blocking(move || cli::create_account(&relay, &token, &name)).await
}

/// A new recovery kit, before the daemon has ever run.
#[tauri::command]
async fn new_kit() -> Result<Value, String> {
    blocking(cli::new_kit).await
}

/// Starts adding this machine to an account: the code to enter elsewhere.
#[tauri::command]
async fn join_start(relay: String, name: String) -> Result<Value, String> {
    blocking(move || cli::join_start(&relay, &name)).await
}

/// Answers once the other machine has.
#[tauri::command]
async fn join_wait() -> Result<Value, String> {
    blocking(cli::join_wait).await
}

#[tauri::command]
async fn join_cancel() -> Result<(), String> {
    blocking(|| {
        cli::join_cancel();
        Ok(())
    })
    .await
}

fn ago(rfc3339: &str) -> String {
    let Ok(t) = chrono_lite(rfc3339) else {
        return String::new();
    };
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0);
    let s = (now - t).max(0);
    match s {
        0..=59 => format!("{s}s ago"),
        60..=3599 => format!("{}m ago", s / 60),
        3600..=86399 => format!("{}h ago", s / 3600),
        _ => format!("{}d ago", s / 86400),
    }
}

/// Parses the UTC-or-offset RFC 3339 times Go writes, to unix seconds.
fn chrono_lite(t: &str) -> Result<i64, ()> {
    let n = |a: usize, b: usize| t.get(a..b).and_then(|s| s.parse::<i64>().ok()).ok_or(());
    let (y, mo, d, h, mi, s) = (
        n(0, 4)?,
        n(5, 7)?,
        n(8, 10)?,
        n(11, 13)?,
        n(14, 16)?,
        n(17, 19)?,
    );
    if y < 1971 {
        return Err(());
    }
    // Days from civil (Howard Hinnant).
    let y2 = if mo <= 2 { y - 1 } else { y };
    let era = y2.div_euclid(400);
    let yoe = y2 - era * 400;
    let doy = (153 * (if mo > 2 { mo - 3 } else { mo + 9 }) + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    let days = era * 146097 + doe - 719468;
    let mut secs = days * 86400 + h * 3600 + mi * 60 + s;
    let tz = t
        .get(19..)
        .unwrap_or("")
        .trim_start_matches(|c: char| c == '.' || c.is_ascii_digit());
    if let (Some(sign), Some(oh), Some(om)) = (
        tz.chars().next(),
        tz.get(1..3).and_then(|v| v.parse::<i64>().ok()),
        tz.get(4..6).and_then(|v| v.parse::<i64>().ok()),
    ) {
        let off = oh * 3600 + om * 60;
        secs += if sign == '+' {
            -off
        } else if sign == '-' {
            off
        } else {
            0
        };
    }
    Ok(secs)
}

#[derive(Clone)]
struct TrayView {
    header: String,
    machines: Vec<String>,
    recent: Vec<String>,
    conflict: Option<String>,
}

fn tray_view() -> TrayView {
    let status = daemon::call("GET", "/v1/status", None, Duration::from_secs(3));
    let Ok(status) = status else {
        return TrayView {
            header: "Portal · daemon not running".into(),
            machines: vec![],
            recent: vec![],
            conflict: None,
        };
    };
    let model =
        daemon::call("GET", "/v1/model", None, Duration::from_secs(3)).unwrap_or(Value::Null);
    // The paper recovery kit is on the account, but it isn't a machine.
    let machines: Vec<Value> = model["machines"]
        .as_array()
        .map(|ms| {
            ms.iter()
                .filter(|m| m["kit"].as_bool() != Some(true))
                .cloned()
                .collect()
        })
        .unwrap_or_default();
    let projects = model["projects"].as_array().cloned().unwrap_or_default();
    let conflicts = model["conflicts"].as_array().cloned().unwrap_or_default();

    let sync = if status["offline"].as_str().is_some_and(|s| !s.is_empty()) {
        "relay unreachable".to_string()
    } else {
        match status["last_sync"].as_str() {
            Some(t) if !t.starts_with("0001") => format!("synced {}", ago(t)),
            _ => "syncing…".into(),
        }
    };
    let n = machines.len();
    let mut header = format!(
        "Portal · {n} machine{} · {sync}",
        if n == 1 { "" } else { "s" }
    );
    if !conflicts.is_empty() {
        header += &format!(
            " · {} conflict{}",
            conflicts.len(),
            if conflicts.len() == 1 { "" } else { "s" }
        );
    }
    let rows = machines
        .iter()
        .map(|m| {
            let id = m["id"].as_str().unwrap_or("");
            let me = m["self"].as_bool() == Some(true);
            let mut state = String::from("not synced yet");
            for p in &projects {
                match p["sync"][id]["state"].as_str() {
                    Some("conflict") => state = "conflict".into(),
                    Some("behind") if state != "conflict" => state = "behind".into(),
                    Some("synced") if state == "not synced yet" => state = "synced".into(),
                    _ => {}
                }
            }
            // Same rule as the app: nothing heard for 10 minutes is offline.
            if let Some(seen) = m["last_seen"]
                .as_str()
                .filter(|t| !t.starts_with("0001"))
                .and_then(|t| chrono_lite(t).ok())
            {
                let now = std::time::SystemTime::now()
                    .duration_since(std::time::UNIX_EPOCH)
                    .map(|d| d.as_secs() as i64)
                    .unwrap_or(0);
                if !me && now - seen > 600 {
                    state = format!(
                        "offline {}",
                        ago(m["last_seen"].as_str().unwrap_or("")).trim_end_matches(" ago")
                    );
                }
            }
            let name = m["name"].as_str().unwrap_or("?");
            let me = if me { " (this machine)" } else { "" };
            let mark = match state.as_str() {
                "conflict" => "●",
                "behind" => "◐",
                "synced" => "○",
                _ => "·",
            };
            format!("{mark}  {name}{me} — {state}")
        })
        .collect();
    let recent = model["history"]
        .as_array()
        .map(|h| {
            h.iter()
                .take(3)
                .map(|e| {
                    let keys: Vec<&str> = ["added", "changed", "removed"]
                        .iter()
                        .flat_map(|k| {
                            e[*k]
                                .as_array()
                                .into_iter()
                                .flatten()
                                .filter_map(|v| v.as_str())
                        })
                        .collect();
                    let what = match keys.len() {
                        0 => e["path"].as_str().unwrap_or("").to_string(),
                        1 => keys[0].to_string(),
                        k => format!("{} +{}", keys[0], k - 1),
                    };
                    format!(
                        "{what} · {} ← {} · {}",
                        e["project"].as_str().unwrap_or(""),
                        e["by"].as_str().unwrap_or(""),
                        ago(e["at"].as_str().unwrap_or(""))
                    )
                })
                .collect()
        })
        .unwrap_or_default();
    let conflict = conflicts.first().map(|c| {
        let p = c["project"].as_str().unwrap_or("");
        format!("Resolve conflict in {}", p.rsplit('/').next().unwrap_or(p))
    });
    TrayView {
        header,
        machines: rows,
        recent,
        conflict,
    }
}

fn tray_menu(app: &AppHandle, v: &TrayView) -> tauri::Result<Menu<tauri::Wry>> {
    let menu = Menu::new(app)?;
    menu.append(&MenuItem::with_id(
        app,
        "status",
        &v.header,
        false,
        None::<&str>,
    )?)?;
    if !v.machines.is_empty() {
        menu.append(&PredefinedMenuItem::separator(app)?)?;
        for (i, m) in v.machines.iter().enumerate() {
            menu.append(&MenuItem::with_id(
                app,
                format!("machine-{i}"),
                m,
                false,
                None::<&str>,
            )?)?;
        }
    }
    if !v.recent.is_empty() {
        menu.append(&PredefinedMenuItem::separator(app)?)?;
        for (i, r) in v.recent.iter().enumerate() {
            menu.append(&MenuItem::with_id(
                app,
                format!("recent-{i}"),
                r,
                false,
                None::<&str>,
            )?)?;
        }
    }
    menu.append(&PredefinedMenuItem::separator(app)?)?;
    if let Some(c) = &v.conflict {
        menu.append(&MenuItem::with_id(app, "resolve", c, true, None::<&str>)?)?;
    }
    if let Some((u, enabled)) = updates::tray() {
        menu.append(&MenuItem::with_id(app, "update", u, enabled, None::<&str>)?)?;
    }
    menu.append(&MenuItem::with_id(
        app,
        "add",
        "Add a machine…",
        true,
        Some("CmdOrCtrl+N"),
    )?)?;
    menu.append(&MenuItem::with_id(
        app,
        "open",
        "Open Portal",
        true,
        Some("CmdOrCtrl+O"),
    )?)?;
    menu.append(&PredefinedMenuItem::separator(app)?)?;
    menu.append(&MenuItem::with_id(
        app,
        "quit",
        "Quit Portal",
        true,
        Some("CmdOrCtrl+Q"),
    )?)?;
    Ok(menu)
}

static REDRAW: OnceLock<mpsc::Sender<()>> = OnceLock::new();

/// Has the tray show what changed in the app itself now, not at its next look
/// at the daemon.
fn redraw_tray() {
    if let Some(tx) = REDRAW.get() {
        let _ = tx.send(());
    }
}

/// Refreshes the tray every few seconds, rebuilding the menu only when what
/// it shows changes (rebuilding closes an open menu on macOS).
fn watch_tray(app: AppHandle) {
    let (tx, redraw) = mpsc::channel();
    let _ = REDRAW.set(tx);
    std::thread::spawn(move || {
        let mut last = String::new();
        let mut v = tray_view();
        loop {
            // Times tick every second; compare without them so an open menu
            // isn't rebuilt under the cursor more than every 30s.
            let sig = format!(
                "{}|{}|{:?}|{:?}|{:?}",
                v.header.split(" · synced").next().unwrap_or(""),
                v.machines.join(","),
                v.conflict,
                v.recent.len(),
                updates::tray()
            );
            let stamp = std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map(|d| d.as_secs() / 30)
                .unwrap_or(0);
            let sig = format!("{sig}|{stamp}");
            if sig != last {
                last = sig;
                let (handle, v) = (app.clone(), v.clone());
                let _ = app.run_on_main_thread(move || {
                    if let (Some(tray), Ok(menu)) =
                        (handle.tray_by_id("portal"), tray_menu(&handle, &v))
                    {
                        let _ = tray.set_menu(Some(menu));
                        let _ = tray.set_tooltip(Some(&v.header));
                    }
                });
            }
            if redraw.recv_timeout(Duration::from_secs(3)).is_err() {
                v = tray_view();
            }
        }
    });
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_dialog::init())
        .invoke_handler(tauri::generate_handler![
            daemon,
            setup,
            start_daemon,
            create_account,
            new_kit,
            join_start,
            join_wait,
            join_cancel,
            pick_folder,
            app_update,
            check_app_update,
            install_app_update
        ])
        .setup(|app| {
            let menu = tray_menu(
                app.handle(),
                &TrayView {
                    header: "Portal".into(),
                    machines: vec![],
                    recent: vec![],
                    conflict: None,
                },
            )?;
            let mut tray = TrayIconBuilder::with_id("portal")
                .tooltip("Portal")
                .menu(&menu)
                .show_menu_on_left_click(true)
                .on_menu_event(|app, event| match event.id.as_ref() {
                    "open" => show_main_window(app),
                    "add" => {
                        show_main_window(app);
                        let _ = app.emit("navigate", "add-machine");
                    }
                    "resolve" => {
                        show_main_window(app);
                        let _ = app.emit("navigate", "conflict");
                    }
                    "update" => {
                        // Settings shows how it goes, and why it failed.
                        show_main_window(app);
                        let _ = app.emit("navigate", "updates");
                        let app = app.clone();
                        tauri::async_runtime::spawn(async move { updates::install(&app).await });
                    }
                    "quit" => {
                        cli::join_cancel();
                        app.exit(0)
                    }
                    _ => {}
                });
            if let Some(icon) = app.default_window_icon() {
                tray = tray.icon(icon.clone());
            }
            tray.build(app)?;
            updates::watch(app.handle())?;
            std::thread::spawn(|| {
                cli::link();
                cli::restart_stale_daemon();
                cli::setup(); // reads the terminal's PATH now, not on first use
            });
            watch_tray(app.handle().clone());
            Ok(())
        })
        .on_window_event(|window, event| {
            // Closing the window keeps Portal running in the tray.
            if let WindowEvent::CloseRequested { api, .. } = event {
                let _ = window.hide();
                api.prevent_close();
            }
        })
        .run(tauri::generate_context!())
        .expect("error while running Portal");
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_go_times() {
        assert_eq!(chrono_lite("1970-01-02T00:00:00Z"), Err(()));
        assert_eq!(chrono_lite("2026-12-10T12:00:00Z"), Ok(1796904000));
        assert_eq!(
            chrono_lite("2026-12-10T13:00:00.123456+01:00"),
            Ok(1796904000)
        );
    }

    #[test]
    fn socket_path_follows_portal_home() {
        std::env::set_var("PORTAL_HOME", "/tmp/ph");
        assert_eq!(
            daemon::socket_path().unwrap(),
            std::path::PathBuf::from("/tmp/ph/daemon.sock")
        );
        let long = format!("/tmp/{}", "x".repeat(120));
        std::env::set_var("PORTAL_HOME", &long);
        let p = daemon::socket_path().unwrap();
        assert!(p.ends_with("d.sock") && p.to_string_lossy().contains("portal-"));
        std::env::remove_var("PORTAL_HOME");
    }
}

/// Against a running daemon: PORTAL_HOME=... cargo test live_tray -- --ignored --nocapture
#[cfg(test)]
mod live {
    #[test]
    #[ignore]
    fn live_tray() {
        let v = super::tray_view();
        println!("{}", v.header);
        for m in &v.machines {
            println!("  {m}");
        }
        for r in &v.recent {
            println!("  {r}");
        }
        println!("{:?}", v.conflict);
        assert!(!v.header.contains("not running"));
    }
}
