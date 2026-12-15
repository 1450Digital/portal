//! App self-update. Release builds carry an updater config, merged in by the
//! release pipeline with the updater's public key, so only releases signed
//! with its private key install. Dev builds have no config and never check.

use std::sync::Mutex;
use std::time::Duration;

use tauri::AppHandle;
use tauri_plugin_updater::{Update, UpdaterExt};

/// A newer signed release, once one is found.
static AVAILABLE: Mutex<Option<Update>> = Mutex::new(None);

const EVERY: Duration = Duration::from_secs(6 * 60 * 60);

/// The tray's "Update to vX" label, while an update waits.
pub fn label() -> Option<String> {
    AVAILABLE
        .lock()
        .ok()?
        .as_ref()
        .map(|u| format!("Update to {}…", u.version))
}

/// The waiting update's version, for the window to show.
pub fn waiting() -> Option<String> {
    AVAILABLE
        .lock()
        .ok()?
        .as_ref()
        .map(|u| u.version.clone())
}

pub fn watch(app: &AppHandle) -> tauri::Result<()> {
    if !app.config().plugins.0.contains_key("updater") {
        return Ok(());
    }
    app.plugin(tauri_plugin_updater::Builder::new().build())?;
    let app = app.clone();
    std::thread::spawn(move || loop {
        if let Ok(updater) = app.updater() {
            if let Ok(Some(u)) = tauri::async_runtime::block_on(updater.check()) {
                if let Ok(mut slot) = AVAILABLE.lock() {
                    *slot = Some(u);
                }
            }
        }
        std::thread::sleep(EVERY);
    });
    Ok(())
}

/// Downloads, verifies and installs the waiting update, then relaunches.
pub fn install(app: &AppHandle) {
    let app = app.clone();
    tauri::async_runtime::spawn(async move {
        let _ = install_now(&app).await;
    });
}

/// install, for the window: it relaunches on success, and says why not.
pub async fn install_now(app: &AppHandle) -> Result<(), String> {
    let Some(u) = AVAILABLE.lock().ok().and_then(|s| s.clone()) else {
        return Err("no update is waiting".into());
    };
    u.download_and_install(|_, _| {}, || {})
        .await
        .map_err(|e| e.to_string())?;
    app.restart();
}
