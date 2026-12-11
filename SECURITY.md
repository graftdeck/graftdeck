# Security Policy

## Supported Versions

Only the latest release of Graftdeck receives security updates. Older releases are not supported.

## Reporting a Vulnerability

Report security vulnerabilities privately through GitHub's "Report a vulnerability" button in the Security tab (GitHub Security Advisories) on this repository.

Do not report security vulnerabilities in public GitHub issues, pull requests, or discussions.

Include the following details in your report:

- Graftdeck version (from `graftdeck --version` or the release tag)
- Host operating system, architecture, and engine (`x86sim`, `xnulinux`, or `android`) if relevant
- Step-by-step instructions to reproduce the issue
- Impact: what an attacker can read, change, or disrupt
- Any suggested fix or workaround, if you have one

## Disclosure Process

Maintainers review reports inside the private security advisory and may ask for more information to confirm the issue. Keep the report private until a fix is released or a disclosure date is agreed.

## Third-Party Software

Graftdeck ships no Apple software. Users provide their own Xcode, and Android support uses AOSP builds. Report vulnerabilities in Apple software, AOSP, or third-party simulator engines to their respective maintainers.
