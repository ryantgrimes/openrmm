-- Software lifecycle: how each installed application is kept current, and how
-- one that is missing is installed (docs/27-software-lifecycle.md).
--
-- device_packages is what a device's package managers (winget, Homebrew, apt,
-- dnf) say about it at the last package scan: which installed applications they
-- manage, under which package id, and whether a newer version is available.
-- The software inventory says what is installed; this says how it is updated.
CREATE TABLE IF NOT EXISTS device_packages (
    agent_id          UUID NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    manager           TEXT NOT NULL,             -- winget | brew-cask | brew | apt | dnf
    package_id        TEXT NOT NULL,
    name              TEXT NOT NULL DEFAULT '',  -- the inventory entry it was matched to, else the manager's name
    installed_version TEXT NOT NULL DEFAULT '',
    available_version TEXT NOT NULL DEFAULT '',  -- empty when the installed version is current
    scanned_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, manager, package_id)
);
CREATE INDEX IF NOT EXISTS idx_device_packages_name ON device_packages (lower(name));

-- The package library: for an application in the catalog, the package that
-- installs it on each operating system. Rows are learned from package scans
-- (source 'scan') or set by hand (source 'manual'), and a manual row is never
-- overwritten by a scan.
CREATE TABLE IF NOT EXISTS software_packages (
    id          UUID PRIMARY KEY,
    name        TEXT NOT NULL,
    publisher   TEXT NOT NULL DEFAULT '',
    os          TEXT NOT NULL,                   -- windows | darwin | linux
    manager     TEXT NOT NULL,
    package_id  TEXT NOT NULL,
    source      TEXT NOT NULL DEFAULT 'scan',    -- scan | manual
    updated_by  TEXT NOT NULL DEFAULT '',
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (name, publisher, os)
);

-- Jobs the server started to scan, update or install packages, so that their
-- results can be read back when they arrive.
CREATE TABLE IF NOT EXISTS software_jobs (
    job_id      UUID PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    agent_id    UUID NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL,                   -- scan | update | install
    identifiers TEXT[] NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- When each device was last scanned, and what kept the scan from reading a
-- package manager ("winget is not installed").
CREATE TABLE IF NOT EXISTS device_package_scans (
    agent_id    UUID PRIMARY KEY REFERENCES agents(id) ON DELETE CASCADE,
    scanned_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    unavailable TEXT NOT NULL DEFAULT ''           -- why no package manager could be read; '' when one was
);
