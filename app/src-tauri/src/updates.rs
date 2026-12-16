//! App self-update. Release builds carry an updater config, merged in by the
//! release pipeline with the updater's public key, so only releases signed
//! with its private key install. Dev builds have no config and never check.
//!
//! Everything the window and the tray show comes from one State here. Each
//! change goes out at once: to the window as an "app-update" event, to the
//! tray as a nudge to redraw.

use std::sync::Mutex;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde_json::{json, Value};
use tauri::{AppHandle, Emitter};
use tauri_plugin_updater::{Error, Update, UpdaterExt};

const EVERY: u64 = 6 * 60 * 60;

/// How often the background loop looks at the clock. It compares times of
/// day, not time slept: a sleeping Mac doesn't count its sleep, so a six-hour
/// sleep() could take days.
const TICK: Duration = Duration::from_secs(30);

/// A connection that says nothing for this long is given up, so a download
/// the network dropped ends as a failure to retry, not as "42%" forever.
const SILENCE: Duration = Duration::from_secs(30);

/// Where an install is.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Step {
    Checking,
    Downloading,
    Installing,
    Reopening,
}

#[derive(Debug)]
struct State {
    /// Counts changes, so the window never goes back to an older one.
    rev: u64,
    /// A release build: it has an updater.
    release: bool,
    /// The app's own version.
    version: String,
    /// The newer signed release, once one is found.
    waiting: Option<String>,
    checking: bool,
    /// When a check last got an answer, and when one was last tried.
    checked: Option<u64>,
    tried: Option<u64>,
    /// Failed checks in a row, and why the last one failed.
    failures: u32,
    check_error: Option<String>,
    /// The install that runs now, and why the last one failed.
    step: Option<Step>,
    got: u64,
    total: Option<u64>,
    install_error: Option<String>,
}

impl State {
    const fn new() -> Self {
        State {
            rev: 0,
            release: false,
            version: String::new(),
            waiting: None,
            checking: false,
            checked: None,
            tried: None,
            failures: 0,
            check_error: None,
            step: None,
            got: 0,
            total: None,
            install_error: None,
        }
    }

    /// Whether the background check should run now: every six hours, sooner
    /// after a failure, and right away if the clock was set back.
    fn due(&self, now: u64) -> bool {
        let wait = match self.failures {
            0 => EVERY,
            1 => 60,
            2 => 5 * 60,
            3 => 15 * 60,
            _ => 60 * 60,
        };
        match self.tried {
            Some(t) if now >= t => now - t >= wait,
            _ => true,
        }
    }

    /// Notes what a check found: the newer version, or None.
    fn found(&mut self, now: u64, r: Result<Option<String>, String>) {
        self.checking = false;
        self.tried = Some(now);
        match r {
            Ok(v) => {
                self.waiting = v;
                self.checked = Some(now);
                self.failures = 0;
                self.check_error = None;
            }
            // What was found before is still out there.
            Err(e) => {
                self.failures += 1;
                self.check_error = Some(e);
            }
        }
    }

    /// Claims the install; false if one runs already.
    fn begin(&mut self) -> bool {
        if self.step.is_some() {
            return false;
        }
        self.step = Some(Step::Checking);
        self.install_error = None;
        (self.got, self.total) = (0, None);
        true
    }

    fn failed(&mut self, why: String) {
        self.step = None;
        self.install_error = Some(why);
    }

    /// Counts a chunk; true when that shows (a new percent, or another
    /// megabyte when the size isn't known).
    fn chunk(&mut self, n: u64, total: Option<u64>) -> bool {
        let shown = |got: u64| match total {
            Some(t) if t > 0 => got * 100 / t,
            _ => got / 1_000_000,
        };
        let before = shown(self.got);
        self.got += n;
        let first = self.total != total;
        self.total = total;
        first || shown(self.got) != before
    }

    /// The tray's line about updates, and whether it can be clicked.
    fn tray(&self) -> Option<(String, bool)> {
        let v = self.waiting.as_deref();
        match (self.step, v) {
            (Some(_), Some(v)) => Some((format!("Updating to {v}…"), false)),
            (Some(_), None) => Some(("Updating Portal…".into(), false)),
            (None, Some(v)) if self.install_error.is_some() => {
                Some((format!("Couldn't update to {v}. Try again…"), true))
            }
            (None, Some(v)) => Some((format!("Update to {v}…"), true)),
            (None, None) => None,
        }
    }

    /// What the window gets (AppUpdate in app/src/updates.ts).
    fn view(&self) -> Value {
        json!({
            "rev": self.rev,
            "release": self.release,
            "version": self.version,
            "waiting": self.waiting,
            "checking": self.checking,
            "checked": self.checked,
            "check_error": self.check_error,
            "step": self.step.map(|s| match s {
                Step::Checking => "checking",
                Step::Downloading => "downloading",
                Step::Installing => "installing",
                Step::Reopening => "reopening",
            }),
            "got": self.got,
            "total": self.total,
            "install_error": self.install_error,
        })
    }
}

static STATE: Mutex<State> = Mutex::new(State::new());

/// One check at a time.
static CHECK: tauri::async_runtime::Mutex<()> = tauri::async_runtime::Mutex::const_new(());

fn state() -> std::sync::MutexGuard<'static, State> {
    STATE.lock().unwrap_or_else(|e| e.into_inner())
}

/// Changes the state and tells the window and the tray.
fn change<T>(app: &AppHandle, f: impl FnOnce(&mut State) -> T) -> T {
    let (out, view, redraw) = {
        let mut s = state();
        let tray = s.tray();
        let out = f(&mut s);
        s.rev += 1;
        (out, s.view(), s.tray() != tray)
    };
    let _ = app.emit("app-update", view);
    if redraw {
        crate::redraw_tray();
    }
    out
}

fn now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or(0)
}

/// The tray's line about updates, and whether it can be clicked.
pub fn tray() -> Option<(String, bool)> {
    state().tray()
}

/// Where updates are, for the window.
pub fn view() -> Value {
    state().view()
}

/// Sets the updater up, and checks in the background from then on.
pub fn watch(app: &AppHandle) -> tauri::Result<()> {
    let release = app.config().plugins.0.contains_key("updater");
    let version = app.package_info().version.to_string();
    change(app, |s| (s.release, s.version) = (release, version));
    if !release {
        return Ok(());
    }
    app.plugin(tauri_plugin_updater::Builder::new().build())?;
    let app = app.clone();
    std::thread::spawn(move || loop {
        let due = {
            let s = state();
            s.step.is_none() && s.due(now())
        };
        if due {
            let _ = tauri::async_runtime::block_on(look(&app));
        }
        std::thread::sleep(TICK);
    });
    Ok(())
}

/// Asks for the newest release now, and returns where updates are.
pub async fn check(app: &AppHandle) -> Value {
    // An install checks by itself first.
    let idle = {
        let s = state();
        s.release && s.step.is_none()
    };
    if idle {
        let _ = look(app).await;
    }
    view()
}

async fn look(app: &AppHandle) -> Result<Option<Update>, String> {
    let _one = CHECK.lock().await;
    change(app, |s| s.checking = true);
    let found = ask(app).await.map_err(|e| why(&e));
    let version = found
        .as_ref()
        .map(|u| u.as_ref().map(|u| u.version.clone()))
        .map_err(Clone::clone);
    change(app, |s| s.found(now(), version));
    found
}

async fn ask(app: &AppHandle) -> Result<Option<Update>, Error> {
    app.updater_builder()
        .configure_client(|c| c.connect_timeout(SILENCE).read_timeout(SILENCE))
        .build()?
        .check()
        .await
}

/// Downloads, verifies and installs the newest release, then relaunches.
/// Does nothing if an install runs already.
pub async fn install(app: &AppHandle) -> Result<(), String> {
    if !change(app, State::begin) {
        return Ok(());
    }
    if let Err(e) = fetch(app).await {
        change(app, |s| s.failed(e.clone()));
        return Err(e);
    }
    change(app, |s| s.step = Some(Step::Reopening));
    app.restart();
}

async fn fetch(app: &AppHandle) -> Result<(), String> {
    // Always a fresh look: a release's signature is only good for the files
    // of that release, and the download address is the same for all of them.
    // With what an earlier check found, a release made since would fail.
    let Some(u) = look(app).await? else {
        return Err("There's nothing newer to install any more.".into());
    };
    change(app, |s| s.step = Some(Step::Downloading));
    let bytes = u
        .download(
            |n, total| {
                if state().chunk(n as u64, total) {
                    change(app, |_| ());
                }
            },
            || {},
        )
        .await
        .map_err(|e| why(&e))?;
    change(app, |s| s.step = Some(Step::Installing));
    tauri::async_runtime::spawn_blocking(move || u.install(bytes).map_err(|e| why(&e)))
        .await
        .map_err(|e| e.to_string())?
}

/// Opened from the disk image, or from where macOS put a quarantined copy.
const CANT_REPLACE: &str = "Portal can't replace itself where it is. Move it to Applications, open it from there and try again.";

/// Why a check or an install failed, as a sentence for a person.
fn why(e: &Error) -> String {
    use std::io::ErrorKind;
    match e {
        Error::Reqwest(e) if e.is_decode() && !e.is_timeout() => {
            "GitHub's answer broke off. Check your network and try again.".into()
        }
        Error::Reqwest(_) => {
            "GitHub, where Portal's releases are, didn't answer. Check your network and try again."
                .into()
        }
        Error::ReleaseNotFound | Error::Network(_) => {
            "GitHub didn't have the download. Try again in a few minutes.".into()
        }
        Error::TargetNotFound(_) | Error::TargetsNotFound(_) => {
            "This release has no build for this Mac.".into()
        }
        Error::Minisign(_)
        | Error::Base64(_)
        | Error::SignatureUtf8(_)
        | Error::SignedVersionMismatch { .. }
        | Error::MissingSignedVersion => {
            "The download isn't signed with Portal's release key, so it wasn't installed. Try again, and tell us if it stays."
                .into()
        }
        Error::TempDirNotOnSameMountPoint => CANT_REPLACE.into(),
        Error::Io(e) => match e.kind() {
            ErrorKind::PermissionDenied => {
                "macOS didn't let Portal replace the app. Try again, and allow it when macOS asks."
                    .into()
            }
            ErrorKind::ReadOnlyFilesystem => CANT_REPLACE.into(),
            ErrorKind::StorageFull => "The disk is full. Make some room and try again.".into(),
            _ => format!("Installing it failed: {e}."),
        },
        Error::PreviousAppNotRestored(p) => format!(
            "Installing it failed, and Portal had to be left at {}. Move it back to Applications.",
            p.display()
        ),
        e => format!("The updater said: {e}."),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const HOUR: u64 = 60 * 60;
    const T: u64 = 1_797_000_000;

    fn release() -> State {
        State {
            release: true,
            version: "0.1.0-alpha.9".into(),
            ..State::new()
        }
    }

    #[test]
    fn checks_at_start_and_every_six_hours() {
        let mut s = release();
        assert!(s.due(T));
        s.found(T, Ok(None));
        assert!(!s.due(T + 6 * HOUR - 1));
        // The clock moved on while the Mac slept: due at the first look.
        assert!(s.due(T + 60 * HOUR));
        // Or it was set back: don't wait for it to catch up.
        assert!(s.due(T - HOUR));
    }

    #[test]
    fn a_failed_check_is_retried_soon() {
        let mut s = release();
        for wait in [60, 5 * 60, 15 * 60, HOUR, HOUR] {
            s.found(T, Err("offline".into()));
            assert!(!s.due(T + wait - 1), "after {} failures", s.failures);
            assert!(s.due(T + wait), "after {} failures", s.failures);
        }
        assert_eq!(s.view()["checked"], Value::Null);
        s.found(T, Ok(None));
        assert!(!s.due(T + HOUR));
        assert_eq!(s.view()["check_error"], Value::Null);
    }

    #[test]
    fn a_failed_check_keeps_the_release_found_before() {
        let mut s = release();
        s.found(T, Ok(Some("0.1.0-alpha.10".into())));
        s.found(T + 1, Err("offline".into()));
        assert_eq!(s.view()["waiting"], "0.1.0-alpha.10");
        assert_eq!(s.view()["check_error"], "offline");
        // A release taken back isn't offered any more.
        s.found(T + 2, Ok(None));
        assert_eq!(s.view()["waiting"], Value::Null);
        assert_eq!(s.tray(), None);
    }

    #[test]
    fn one_install_at_a_time() {
        let mut s = release();
        s.found(T, Ok(Some("0.1.0-alpha.10".into())));
        assert!(s.begin());
        assert!(!s.begin(), "a second click started a second download");
        s.step = Some(Step::Downloading);
        assert!(!s.begin());
        s.failed("offline".into());
        assert_eq!(s.view()["install_error"], "offline");
        assert!(s.begin(), "a failed install can be tried again");
        assert_eq!(s.view()["install_error"], Value::Null);
        assert_eq!(s.view()["got"], 0);
    }

    #[test]
    fn the_tray_says_where_it_is() {
        let mut s = release();
        assert_eq!(s.tray(), None);
        s.found(T, Ok(Some("0.1.0-alpha.10".into())));
        assert_eq!(s.tray(), Some(("Update to 0.1.0-alpha.10…".into(), true)));
        s.begin();
        assert_eq!(
            s.tray(),
            Some(("Updating to 0.1.0-alpha.10…".into(), false))
        );
        s.failed("offline".into());
        assert_eq!(
            s.tray(),
            Some(("Couldn't update to 0.1.0-alpha.10. Try again…".into(), true))
        );
    }

    #[test]
    fn progress_shows_by_the_percent() {
        let mut s = release();
        s.begin();
        assert!(s.chunk(1, Some(1000)), "the size is new");
        assert!(!s.chunk(8, Some(1000)));
        assert!(s.chunk(1, Some(1000)));
        assert_eq!(s.view()["got"], 10);
        assert_eq!(s.view()["total"], 1000);
        // No size given: by the megabyte.
        let mut s = release();
        s.begin();
        assert!(!s.chunk(999_999, None));
        assert!(s.chunk(1, None));
        assert_eq!(s.view()["total"], Value::Null);
    }

    #[test]
    fn failures_in_plain_words() {
        let io = |k| why(&Error::Io(std::io::Error::from(k)));
        assert!(io(std::io::ErrorKind::ReadOnlyFilesystem).contains("Move it to Applications"));
        assert!(io(std::io::ErrorKind::StorageFull).contains("disk is full"));
        assert!(io(std::io::ErrorKind::PermissionDenied).contains("macOS"));
        assert!(why(&Error::ReleaseNotFound).contains("few minutes"));
        assert!(why(&Error::TargetsNotFound(vec![])).contains("no build for this Mac"));
        assert!(why(&Error::SignatureUtf8("x".into())).contains("signed"));
    }
}
