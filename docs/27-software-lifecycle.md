# Software lifecycle

The Software tab ([26-software-catalog.md](26-software-catalog.md)) says what is
installed. This adds what happens next: how each application is kept current,
and how it is installed on a device that lacks it.

It runs entirely on the server, through ordinary script jobs. Agents need no
update.

## Package scan

Once a day (and after every update or install), the server runs a read-only
scan job on each online device. The scan asks the device's package manager
what it manages:

| System  | Package manager                     | Updates offered by |
|---------|-------------------------------------|--------------------|
| Windows | winget (and Microsoft Store, listed only) | `winget upgrade` |
| macOS   | Homebrew casks                      | `brew outdated --cask` |
| Linux   | apt or dnf                          | the OS patch scan  |

Each package is matched to the inventory entry it belongs to, so the catalog
can say, per application, which manager owns it on how many devices and how
many of those are behind.

- Windows jobs run as SYSTEM, which has no winget on its PATH; the scripts find
  winget.exe under `Program Files\WindowsApps`.
- Homebrew refuses to run as root, so the scripts run it as the user who owns
  the Homebrew install. A Mac without Homebrew reports that, and is skipped.
- Casks that update themselves (`auto_updates`) are not offered as updates.

## Updates are patches

An update a scan finds becomes a patch with identifier `app:<manager>:<id>`
and the class **application**. It is approved, declined, scheduled into
maintenance windows and counted in compliance exactly like an OS patch. Add
`application` to a patch policy's auto-approve classes to keep applications
current without a click.

When an approved application update is dispatched, the server runs an update
job instead of sending it to the agent's patch installer, and the job's
per-package result marks each patch installed or failed. Linux packages are
already in the OS patch scan and are not duplicated.

### Install type fixes

winget does not upgrade a package across install technologies: an update
that needs one fails with exit code -1978335090 ("the install technology is
different from the current version installed"). For packages where removing
the old install is known to be safe, the server then fixes it by itself,
without approval, since the update was approved:

| Package | Fix |
|---|---|
| `Microsoft.PowerShell` | PowerShell 7.7 and later ship only as MSIX. winget downloads the current MSIX (checking its hash), it is provisioned for every user of the PC, and only once it is there is the old install removed: what PowerShell's .exe installer registered (through its cached copy, which removes its MSI with it), then any MSI left. Each person gets it at their next sign-in. |

A device gets at most one fix per package in 30 days, so a fix that fails is
not repeated; its reason shows on the update like any failure. While the fix
runs, the device's Software tab says so. Any other package that fails this way
only shows the reason.

## Install source and installing what is missing

The install source says how an application is installed on each system:
a package manager and a package ID. Scans learn it from devices that already
have the application through winget or Homebrew (not apt or dnf, whose
packages are mostly parts of the system); a person with
`patches.manage` can set or change it, and a source set by hand is never
replaced by a scan. Microsoft Store packages are not learned: a job cannot
install them.

**Missing** lists the devices in scope that report an inventory, run a
system the application has a source for, and lack it. **Install** proposes one
install job per device. Nothing runs until the jobs are approved, as with any
proposed job.

## From the device

A device's **Software** tab lists what its package manager manages there, with
the version installed and any update offered.

- **Update** (one application, or all of them) approves that update for this
  device and installs it now. It takes `patches.manage`, as installing patches
  on a device does, and is recorded as a patch approval. Linux packages are
  updated through the OS patches and say so.
- **Install** puts a package on this device: one from the install library for
  its system, or any package ID typed in. It creates a job that waits for
  approval, like Run script; a person allowed to skip approval can run it at
  once. It takes `jobs.create`.
- **Scan now** refreshes the list without waiting for the daily scan.

## API

| Method | Path | Permission |
|--------|------|------------|
| GET    | `/api/software/library?name=&publisher=` | `reports.view` |
| PUT    | `/api/software/library` | `patches.manage` |
| DELETE | `/api/software/library?name=&publisher=&os=` | `patches.manage` |
| GET    | `/api/software/missing?name=&publisher=` (+ scope filters) | `reports.view` |
| POST   | `/api/software/install` `{name, publisher, device_ids}` | `jobs.create` |
| POST   | `/api/software/scan` `{device_ids}` | `patches.manage` |
| GET    | `/api/devices/{id}/software` | `devices.view` |
| POST   | `/api/devices/{id}/software/update` `{identifiers}` | `patches.manage` |
| POST   | `/api/devices/{id}/software/install` `{manager, package_id, name, run_now}` | `jobs.create` |

`GET /api/software` gains `channels`, `outdated` and `installable_on` per
application; `GET /api/software/installs` gains `manager`, `package_id` and
`available` per device.

## Limits

- Package IDs are checked against a strict pattern per manager before they are
  put in a script.
- Package-manager output formats differ by version and language. The winget
  table is read by position when its headers are not English, and IDs it cuts
  short are completed from `winget export`.
