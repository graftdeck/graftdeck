# Security Policy

## Supported Versions

Only the latest release of Graftdeck receives security updates. Older releases are not supported.

## Reporting a Vulnerability

Report security vulnerabilities privately through GitHub's "Report a vulnerability" button in the Security tab (GitHub Security Advisories) on this repository.

Do not report security vulnerabilities in public GitHub issues, pull requests, or discussions.

Include the following details in your report:

- Graftdeck version (from `graftdeck version` or the release tag)
- Host operating system, architecture, and engine (`x86sim`, `xnulinux`, or `android`) if relevant
- Step-by-step instructions to reproduce the issue
- Impact: what an attacker can read, change, or disrupt
- Any suggested fix or workaround, if you have one

## Disclosure Process

Maintainers review reports inside the private security advisory and may ask for more information to confirm the issue. Keep the report private until a fix is released or a disclosure date is agreed.

## Release signatures

From v0.9.0-rc.8, every release has a `SHA256SUMS` file listing the SHA-256 of each file, signed with the Graftdeck
release key by `ssh-keygen -Y sign` in the namespace `release@graftdeck` (`SHA256SUMS.sig`). `install.sh`,
`install.ps1` and `graftdeck update` install nothing unless that signature and the SHA-256 match. The public key is
[internal/release/release.pub](internal/release/release.pub) (fingerprint `SHA256:4cB1vNFvsvPeLiU7VIpeAB7s5Dsk1SqdOjaPM+zDCLM`);
`graftdeck update` has it built in and each release's installers carry it. The check covers what they download; files
you name yourself are used as they are: `--from FILE` (`-From FILE`), scripts placed beside `install.ps1` (as in a
checkout), and a `graftdeck update --url file:///FOLDER` folder without `SHA256SUMS.sig` (installed with a warning,
checked against its `SHA256SUMS` only).

To check a release by hand, put `release.pub`, `SHA256SUMS`, `SHA256SUMS.sig` and the files in one folder and run
(OpenSSH 8.1 or later):

    echo "graftdeck namespaces=\"release@graftdeck\" $(cut -d' ' -f1,2 release.pub)" > allowed_signers
    ssh-keygen -Y verify -f allowed_signers -I graftdeck -n release@graftdeck -s SHA256SUMS.sig < SHA256SUMS
    sha256sum --check --ignore-missing SHA256SUMS        # macOS: shasum -a 256 --check --ignore-missing SHA256SUMS

On Windows, use `cmd /c` so the file reaches ssh-keygen byte for byte:

    cmd /c "%SystemRoot%\System32\OpenSSH\ssh-keygen.exe -Y verify -f allowed_signers -I graftdeck -n release@graftdeck -s SHA256SUMS.sig < SHA256SUMS"

The one-line installers check everything they download, but not themselves: `curl … install.sh` and
`irm … install.ps1 | iex` trust the HTTPS connection to GitHub for the installer itself. To check it too, download it
with `SHA256SUMS` and `SHA256SUMS.sig`, run the commands above, then run the file.

Releases v0.9.0-rc.1 to v0.9.0-rc.7 were published before signing and have no `SHA256SUMS.sig`.

## Third-Party Software

Graftdeck ships no Apple software. Users provide their own Xcode, and Android support uses AOSP builds. Report vulnerabilities in Apple software, AOSP, or third-party simulator engines to their respective maintainers.
