use std::env;
use std::path::{Path, PathBuf};
use std::process::Command;

fn main() {
    sidecar();
    tauri_build::build()
}

/// The app carries the portal CLI in its bundle (bundle.externalBin), so a
/// Mac needs only the app. Tauri wants it at binaries/portal-<target>: this
/// builds it from the Go code in this repo, unless a release has already put
/// signed binaries there (PORTAL_SIDECAR=prebuilt).
fn sidecar() {
    println!("cargo:rerun-if-env-changed=PORTAL_SIDECAR");
    let target = env::var("TARGET").expect("cargo sets TARGET");
    let dir = PathBuf::from("binaries");
    let out = dir.join(format!("portal-{target}"));
    if env::var("PORTAL_SIDECAR").as_deref() == Ok("prebuilt") {
        assert!(
            out.exists(),
            "PORTAL_SIDECAR=prebuilt, but {} is missing",
            out.display()
        );
        return;
    }
    for p in [
        "../../cmd",
        "../../internal",
        "../../go.mod",
        "../../go.sum",
    ] {
        println!("cargo:rerun-if-changed={p}");
    }
    let (goos, goarch) = match target.split('-').collect::<Vec<_>>()[..] {
        ["aarch64", "apple", ..] => ("darwin", "arm64"),
        ["x86_64", "apple", ..] => ("darwin", "amd64"),
        ["aarch64", _, "linux", ..] => ("linux", "arm64"),
        ["x86_64", _, "linux", ..] => ("linux", "amd64"),
        _ => panic!("portal has no build for {target}"),
    };
    std::fs::create_dir_all(&dir).expect("creating binaries/");
    // Same version stamp as `make build`, so a dev app's CLI says what it is.
    let version = Command::new("git")
        .args(["describe", "--tags", "--always", "--dirty"])
        .current_dir("../..")
        .output()
        .ok()
        .filter(|o| o.status.success())
        .map(|o| String::from_utf8_lossy(&o.stdout).trim().to_string())
        .unwrap_or_else(|| "0.0.0-dev".into());
    let ldflags =
        format!("-s -w -X github.com/mohamed-aalabou/portal/internal/version.Version={version}");
    let status = Command::new("go")
        .args(["build", "-trimpath", "-ldflags", &ldflags, "-o"])
        .arg(Path::new("app/src-tauri").join(&out))
        .arg("./cmd/portal")
        .current_dir("../..")
        .env("CGO_ENABLED", "0")
        .env("GOOS", goos)
        .env("GOARCH", goarch)
        .status()
        .expect("building the portal CLI for the app needs Go (https://go.dev/dl)");
    assert!(status.success(), "go build ./cmd/portal failed");

    // `tauri build --target universal-apple-darwin` builds each arch, then
    // looks for a universal sidecar: make one once both halves exist.
    let arm = dir.join("portal-aarch64-apple-darwin");
    let x86 = dir.join("portal-x86_64-apple-darwin");
    if goos == "darwin" && arm.exists() && x86.exists() {
        let _ = Command::new("lipo")
            .args(["-create", "-output"])
            .arg(dir.join("portal-universal-apple-darwin"))
            .args([&arm, &x86])
            .status();
    }
}
