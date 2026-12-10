/* screens-software.jsx — Software: the fleet read by application instead of by
   machine. One row per application, with how many devices have it and on which
   versions; opening a row lists those devices. The server builds the catalog
   from each device's latest inventory, inside the caller's access scope.
   A daily package scan adds how each application is kept current (the package
   manager that owns it and the updates it offers, which patch policies approve
   like any other patch) and how it is installed where it is missing. */

// Package managers by the names their users know them by. Product names, the
// same in every language.
const SOFTWARE_MANAGERS = { winget: 'winget', msstore: 'Microsoft Store', 'brew-cask': 'Homebrew', apt: 'apt', dnf: 'dnf' };
// The managers an install source can name, and the system each installs on.
const SOFTWARE_SOURCE_MANAGERS = [['winget', 'windows'], ['brew-cask', 'darwin'], ['apt', 'linux'], ['dnf', 'linux']];

// A catalog row is one name, one publisher and one kind; the server never
// returns two rows that agree on all three.
function softwareKey(app) {
  return [app.kind, app.name, app.publisher].join('\u0000');
}

// The versions an inventory actually named. An install that reported none says
// nothing about which one is there, so it never makes a second version. The
// server applies the same rule to multiple_versions, which keeps this screen
// and the AI tool agreeing on what has drifted.
function softwareKnownVersions(app) {
  return (app.versions || []).filter((v) => v.version);
}

// The operating systems an entry was found on, as the console names them. The
// agent reports GOOS, and two spellings of one family are one icon.
function softwareFamilies(app) {
  return [...new Set((app.os || []).map((os) => window.osFamily(os)))];
}

// softwareMatches is the row filters of the screen. They choose which entries
// are listed and never change a count: the device numbers stay those of the
// selected client or site, whatever is typed in the search box.
function softwareMatches(app, { needle, os, multiple, updates }) {
  if (needle && !(app.name.toLowerCase().includes(needle) || (app.publisher || '').toLowerCase().includes(needle))) return false;
  if (os && os !== 'all' && !softwareFamilies(app).includes(os)) return false;
  if (multiple && softwareKnownVersions(app).length < 2) return false;
  if (updates && !(app.outdated > 0)) return false;
  return true;
}

const SOFTWARE_SORT = {
  name: (app) => app.name,
  publisher: (app) => app.publisher || '',
  devices: (app) => app.devices,
  versions: (app) => softwareKnownVersions(app).length,
};

// sortSoftware returns a sorted copy. The catalog arrives most installed
// first and the sort is stable, so that order is what settles every tie.
function sortSoftware(list, key, dir) {
  const value = SOFTWARE_SORT[key] || SOFTWARE_SORT.devices;
  const sign = dir === 'desc' ? -1 : 1;
  return list.slice().sort((a, b) => {
    const x = value(a), y = value(b);
    if (typeof x === 'number') return sign * (x - y);
    // No publisher goes last either way, as an empty cell does in the device list.
    if (!x !== !y) return x ? -1 : 1;
    return sign * x.localeCompare(y, undefined, { sensitivity: 'base', numeric: true });
  });
}

// One version as a person reads it: an install that named none still has to be
// called something in a list and in a spreadsheet.
function softwareVersionLabel(version) {
  return version || t('software.unknownVersion');
}

// The catalog as a spreadsheet: one line per entry, with the spread of versions
// in a single cell so the file can still be sorted by application.
function softwareCatalogCSV(apps) {
  const headers = [t('rep.col.name'), t('software.col.publisher'), t('software.col.kind'), t('nav.devices'),
    t('software.col.versions'), t('software.col.newest'), t('software.col.breakdown'), t('rep.col.os')];
  return toCSV(headers, apps.map((app) => {
    const known = softwareKnownVersions(app);
    return [app.name, app.publisher, tEnum('software.kindLabel', app.kind), app.devices, known.length, known[0]?.version || '',
      (app.versions || []).map((v) => softwareVersionLabel(v.version) + ' (' + v.devices + ')').join('; '),
      softwareFamilies(app).join(', ')];
  }));
}

// The devices behind one entry, one line per device and version.
function softwareInstallsCSV(app, rows) {
  const headers = [t('rep.col.name'), t('software.col.publisher'), t('rep.col.version'), t('rep.col.hostname'), t('rep.col.description'),
    t('rep.col.client'), t('rep.col.site'), t('rep.col.department'), t('rep.col.os'), t('rep.col.status'), t('software.col.collected')];
  return toCSV(headers, rows.map((r) => [app.name, r.publisher, r.version, r.hostname, r.description || '',
    r.client, r.site, r.department, window.osLabel(r.os), r.status, r.collected_at || '']));
}

// SoftwareLifecycle is the part of the drawer that looks forward: how the
// application is kept current on the devices that have it, where it comes
// from, and installing it on the devices that lack it. An install is proposed,
// never run: it waits for approval like any job somebody else could have asked
// for.
function SoftwareLifecycle({ app, scope }) {
  const { can } = useAuth();
  const toast = useToast();
  const canManage = can('patches.manage');
  const canInstall = can('jobs.create');
  const channels = app.channels || [];
  const libraryQ = useQuery(['software-library', softwareKey(app)], () => api.softwareLibrary({ name: app.name, publisher: app.publisher }));
  const missingQ = useQuery(['software-missing', softwareKey(app), scope.scope || '', scope.id || ''],
    () => api.softwareMissing({ name: app.name, publisher: app.publisher, ...scope }), { invalidateOn: ['devices', 'org'] });
  const library = libraryQ.data?.packages || [];
  const missing = missingQ.data?.devices || [];
  const [editing, setEditing] = useState(null); // { manager, package_id } while the form is open
  const [confirming, setConfirming] = useState(false);
  const [save, saving] = useMutation((pkg) => api.setSoftwareLibrary(pkg));
  const [install, installing] = useMutation((ids) => api.installSoftware({ name: app.name, publisher: app.publisher, deviceIds: ids }));

  const submitSource = async (e) => {
    e.preventDefault();
    try {
      await save({ name: app.name, publisher: app.publisher || '', manager: editing.manager, package_id: editing.package_id.trim() });
      setEditing(null);
      toast?.success?.(t('software.library.saved'));
      libraryQ.refetch(); missingQ.refetch();
    } catch (err) { toast?.error?.(t('software.library.failed'), err.message); }
  };
  const removeSource = async (pkg) => {
    try {
      await api.deleteSoftwareLibrary({ name: app.name, publisher: app.publisher, os: pkg.os });
      toast?.success?.(t('software.library.removed'));
      libraryQ.refetch(); missingQ.refetch();
    } catch (err) { toast?.error?.(t('software.library.failed'), err.message); }
  };
  const proposeInstall = async () => {
    try {
      const plan = await install(missing.map((d) => d.device_id));
      toast?.success?.(tn('software.missing.proposed', plan.jobs || 0), t('software.missing.proposedHint'));
      missingQ.refetch();
    } catch (err) { toast?.error?.(t('software.missing.failed'), err.message); }
  };
  const heading = (label) => <h3 className="text-[12px] font-semibold uppercase tracking-wide text-faint mb-2">{label}</h3>;

  return (
    <div className="mb-5 space-y-5">
      <section>
        {heading(t('software.channels.title'))}
        {channels.length ? (
          <div className="rounded-xl border border-line bg-card divide-y divide-line">
            {channels.map((c) => (
              <div key={c.manager + '\u0000' + c.package_id} className="flex items-center gap-3 px-3 py-2">
                <span className="w-[112px] shrink-0 text-[12.5px] text-ink">{SOFTWARE_MANAGERS[c.manager] || c.manager}</span>
                <span className="flex-1 min-w-0 truncate mono text-[12px] text-muted" title={c.package_id}>{c.package_id}</span>
                <span className="shrink-0 text-[12px] text-muted tabular">{tn('bulk.devices', c.devices)}</span>
                {c.outdated > 0
                  ? <span className="shrink-0 rounded-md bg-brandsoft text-brandhi text-[11px] font-medium px-1.5 py-0.5" title={c.latest ? t('software.updateTo', { version: c.latest }) : undefined}>{tn('software.channels.outdated', c.outdated)}</span>
                  : <span className="shrink-0 text-[11.5px] text-ok">{t('software.channels.current')}</span>}
              </div>
            ))}
          </div>
        ) : <p className="text-[12.5px] text-muted">{t('software.channels.none')}</p>}
        {app.outdated > 0 && <p className="text-[11.5px] text-faint mt-2">{t('software.channels.policyHint')}</p>}
      </section>

      <section>
        <div className="flex items-center justify-between gap-3 mb-2">
          <h3 className="text-[12px] font-semibold uppercase tracking-wide text-faint">{t('software.library.title')}</h3>
          {canManage && !editing && <Button size="sm" variant="ghost" icon="plus" onClick={() => setEditing({ manager: 'winget', package_id: '' })}>{t('software.library.add')}</Button>}
        </div>
        {libraryQ.loading ? <Skeleton className="h-7 w-full" /> : library.length ? (
          <div className="rounded-xl border border-line bg-card divide-y divide-line">
            {library.map((pkg) => (
              <div key={pkg.os} className="flex items-center gap-3 px-3 py-2">
                <OsIcon os={pkg.os} size={14} className="text-faint shrink-0" />
                <span className="w-[96px] shrink-0 text-[12.5px] text-ink">{SOFTWARE_MANAGERS[pkg.manager] || pkg.manager}</span>
                <span className="flex-1 min-w-0 truncate mono text-[12px] text-muted" title={pkg.package_id}>{pkg.package_id}</span>
                <span className="shrink-0 text-[11.5px] text-faint hidden sm:inline">{pkg.source === 'manual' ? t('software.library.setBy', { name: pkg.updated_by || '—' }) : t('software.library.learned')}</span>
                {canManage && <>
                  <Button size="sm" variant="ghost" onClick={() => setEditing({ manager: pkg.manager, package_id: pkg.package_id })}>{t('action.edit')}</Button>
                  <Button size="sm" variant="ghost" onClick={() => removeSource(pkg)}>{t('action.remove')}</Button>
                </>}
              </div>
            ))}
          </div>
        ) : !editing && <p className="text-[12.5px] text-muted">{t('software.library.none')}</p>}
        {editing && (
          <form onSubmit={submitSource} className="mt-2 flex flex-wrap items-center gap-2 rounded-xl border border-line bg-card p-2.5">
            <Select aria-label={t('software.library.manager')} value={editing.manager} onChange={(e) => setEditing({ ...editing, manager: e.target.value })} className="w-auto min-w-[150px]">
              {SOFTWARE_SOURCE_MANAGERS.map(([m, os]) => <option key={m} value={m}>{SOFTWARE_MANAGERS[m] + ' · ' + window.osLabel(os)}</option>)}
            </Select>
            <input aria-label={t('software.library.packageId')} placeholder={t('software.library.packageId')} value={editing.package_id}
              onChange={(e) => setEditing({ ...editing, package_id: e.target.value })} className={cx(inputCls, 'flex-1 min-w-[180px] mono')} autoFocus />
            <Button size="sm" variant="ghost" type="button" onClick={() => setEditing(null)}>{t('action.cancel')}</Button>
            <Button size="sm" type="submit" disabled={saving || !editing.package_id.trim()}>{t('action.save')}</Button>
          </form>
        )}
      </section>

      <section>
        {heading(t('software.missing.title'))}
        {missingQ.loading ? <Skeleton className="h-7 w-full" /> : missingQ.error ? (
          <p className="text-[12.5px] text-bad">{missingQ.error.message}</p>
        ) : !library.length ? (
          <p className="text-[12.5px] text-muted">{t('software.missing.noSource')}</p>
        ) : missing.length ? (
          <div className="rounded-xl border border-line bg-card px-3 py-2.5 flex items-center gap-3">
            <div className="flex-1 min-w-0">
              <div className="text-[13px] text-ink">{tn('software.missing.count', missing.length)}</div>
              <div className="text-[11.5px] text-faint truncate" title={missing.map((d) => d.hostname).join(', ')}>{missing.slice(0, 6).map((d) => d.hostname).join(', ')}{missing.length > 6 ? '…' : ''}</div>
            </div>
            {canInstall && <Button size="sm" icon="download" disabled={installing} onClick={() => setConfirming(true)}>{t('software.missing.install')}</Button>}
          </div>
        ) : <p className="text-[12.5px] text-muted">{t('software.missing.none')}</p>}
      </section>

      <ConfirmDialog open={confirming} onClose={() => setConfirming(false)} onConfirm={proposeInstall}
        title={t('software.missing.confirmTitle', { name: app.name })}
        body={tn('software.missing.confirmBody', missing.length)} confirmLabel={t('software.missing.install')} />
    </div>
  );
}

// SoftwareDetail lists the devices behind one catalog row. It is mounted once
// per row (the screen keys it), so its query and its version filter start clean
// for each application. hidden takes the drawer off screen without unmounting
// it while a device opened from the list is shown on top: every open drawer
// hears Escape, and two of them would both close on one key press.
function SoftwareDetail({ app, scope, hidden, onClose, onOpenDevice }) {
  const toast = useToast();
  const [version, setVersion] = useState(null);
  // The row's own kind and publisher go with the name. The same name can be an
  // application on one operating system and a component on another, or come
  // from two publishers, and the list here has to add up to the count that was
  // clicked — an empty publisher included, which is why it is sent as it is.
  const installsQ = useQuery(['software-installs', softwareKey(app), scope.scope || '', scope.id || ''],
    () => api.softwareInstalls({ name: app.name, publisher: app.publisher, kind: app.kind, ...scope }),
    { invalidateOn: ['devices', 'org'] });
  const installs = installsQ.data?.installs || [];
  const rows = version === null ? installs : installs.filter((r) => r.version === version);
  const versions = app.versions || [];
  const families = softwareFamilies(app);

  const exportCSV = () => {
    if (!rows.length) { toast?.info?.(t('rep.nothingToExport'), t('software.installsGone')); return; }
    const slug = app.name.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 40);
    downloadText('software-' + (slug || 'installs') + '-' + new Date().toISOString().slice(0, 10) + '.csv', softwareInstallsCSV(app, rows), 'text/csv');
    toast?.success?.(t('rep.csvDownloaded'), tn('rep.rowsExported', rows.length));
  };

  return (
    <Drawer open={!hidden} onClose={onClose} width="max-w-[860px]">
      <div className="px-5 pt-4 pb-4 border-b border-line">
        <div className="flex items-start gap-3">
          <div className="h-11 w-11 rounded-xl bg-elevated border border-line flex items-center justify-center text-muted shrink-0"><Icon name="package" size={22} /></div>
          <div className="min-w-0 flex-1">
            <h2 className="text-[17px] font-semibold text-ink tracking-tight break-words">{app.name}</h2>
            <div className="text-[12.5px] text-muted mt-0.5 flex items-center gap-2 flex-wrap">
              <span>{app.publisher || t('software.noPublisher')}</span>
              <span className="text-faint">·</span><span>{tEnum('software.kindLabel', app.kind)}</span>
              <span className="text-faint">·</span><span>{tn('bulk.devices', app.devices)}</span>
              {families.length > 0 && <><span className="text-faint">·</span>
                <span className="flex items-center gap-1.5">{families.map((family) => <span key={family} className="inline-flex items-center gap-1"><OsIcon os={family} size={13} />{family}</span>)}</span></>}
            </div>
          </div>
          <button onClick={onClose} aria-label={t('action.close')} className="text-faint hover:text-ink p-1.5 -mr-1.5"><Icon name="close" size={18} /></button>
        </div>
      </div>

      <div className="flex-1 min-h-0 overflow-y-auto scroll-area px-5 py-4">
        <SoftwareLifecycle app={app} scope={scope} />
        {/* Versions come from the row that was clicked, so they are on screen
            before the device list has loaded. Each one narrows that list. */}
        <div className="flex items-center justify-between gap-3 mb-2">
          <h3 className="text-[12px] font-semibold uppercase tracking-wide text-faint">{t('software.versionsTitle')}</h3>
          {version !== null && <Button size="sm" variant="ghost" onClick={() => setVersion(null)}>{t('software.allVersions')}</Button>}
        </div>
        <div className="rounded-xl border border-line bg-card p-1.5 max-h-[232px] overflow-y-auto scroll-area">
          {versions.map((v) => {
            const active = version === v.version;
            return (
              <button key={v.version} type="button" aria-pressed={active} onClick={() => setVersion(active ? null : v.version)}
                className={cx('w-full flex items-center gap-3 px-2.5 py-1.5 rounded-lg text-left transition-colors', active ? 'bg-brandsoft' : 'hover:bg-elevated')}>
                <span className={cx('w-[40%] shrink-0 truncate text-[12.5px]', v.version ? 'mono text-ink' : 'text-faint')} title={v.version}>{softwareVersionLabel(v.version)}</span>
                <progress className="version-share flex-1 min-w-0" value={v.devices} max={Math.max(app.devices, 1)} aria-hidden="true" />
                <span className="w-[104px] shrink-0 text-right text-[12px] text-muted tabular">{tn('bulk.devices', v.devices)}</span>
              </button>
            );
          })}
        </div>

        <div className="flex items-center justify-between gap-3 mt-5 mb-2">
          <h3 className="text-[12px] font-semibold uppercase tracking-wide text-faint">
            {t('software.installedOn')}{version !== null && <span className="normal-case tracking-normal font-normal text-muted"> · {softwareVersionLabel(version)}</span>}
          </h3>
          <Button size="sm" variant="secondary" icon="download" onClick={exportCSV} disabled={installsQ.loading || !rows.length}>{t('chat.downloadCsv')}</Button>
        </div>
        <div className="rounded-xl border border-line bg-card overflow-hidden">
          {installsQ.error ? (
            <EmptyState icon="alert" title={t('software.installsFailed')} msg={installsQ.error.message} />
          ) : installsQ.loading ? (
            <div className="p-3 space-y-2">{Array.from({ length: 5 }).map((_, i) => <Skeleton key={i} className="h-6 w-full" />)}</div>
          ) : !rows.length ? (
            <EmptyState icon="package" title={t('rep.noData')} msg={t('software.installsGone')} />
          ) : (
            // Fixed columns, so a long hostname is cut to its cell instead of
            // pushing the status out of a panel that cannot scroll sideways.
            // The fixed widths hold the longest label of any language. Where
            // the panel is too narrow for a column, its text moves under the
            // hostname — the client and site first, on a phone the version as
            // well — so which machine has which version is never off screen.
            // Only the age of the inventory has no place on a phone; the CSV
            // carries it.
            <table className="w-full text-left table-fixed">
              <thead>
                <tr className="text-[11px] uppercase tracking-wide text-faint border-b border-line">
                  <th className="font-semibold px-3 py-2">{t('rep.col.hostname')}</th>
                  <th className="font-semibold px-3 py-2 hidden sm:table-cell w-[30%] md:w-[22%] lg:w-[17%]">{t('rep.col.version')}</th>
                  <th className="font-semibold px-3 py-2 hidden lg:table-cell w-[28%]">{t('rep.col.client')}</th>
                  <th className="font-semibold px-3 py-2 w-[120px]">{t('rep.col.status')}</th>
                  <th className="font-semibold px-3 py-2 hidden md:table-cell w-[136px] text-right">{t('software.col.collected')}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rows.map((r) => {
                  const place = [r.client, r.site].filter(Boolean).join(' · ');
                  return (
                    <tr key={r.device_id + '\u0000' + r.publisher + '\u0000' + r.version} data-agent-id={r.device_id}
                      onClick={onOpenDevice ? () => onOpenDevice(r.device_id) : undefined}
                      className={cx('group', onOpenDevice && 'cursor-pointer hover:bg-white/[0.02] transition')}>
                      <td className="px-3 py-2">
                        <div className="flex items-center gap-2 min-w-0">
                          <OsIcon os={r.os} size={14} className="text-faint shrink-0" />
                          {/* A button with no handler of its own: Enter on it is a
                              click, and the click reaches the row like any other. */}
                          {onOpenDevice
                            ? <button type="button" title={t('site.openDevice')} className="min-w-0 truncate text-left text-[13px] font-medium text-ink group-hover:text-brandhi transition-colors">{r.hostname}</button>
                            : <span className="min-w-0 truncate text-[13px] font-medium text-ink">{r.hostname}</span>}
                        </div>
                        <div className={cx('sm:hidden text-[11.5px] truncate ps-[22px]', r.version ? 'mono text-muted' : 'text-faint')}>{softwareVersionLabel(r.version)}</div>
                        {place && <div className="lg:hidden text-[11.5px] text-muted truncate ps-[22px]">{place}</div>}
                        {r.description && <div className="text-[11.5px] text-faint truncate ps-[22px]">{r.description}</div>}
                      </td>
                      <td className={cx('px-3 py-2 hidden sm:table-cell text-[12px] truncate', r.version ? 'mono text-muted' : 'text-faint')} title={r.version}>
                        {softwareVersionLabel(r.version)}
                        {r.available && <span className="block truncate font-sans text-[11px] text-brandhi" title={r.available}>{t('software.updateTo', { version: r.available })}</span>}
                      </td>
                      <td className="px-3 py-2 hidden lg:table-cell text-[12.5px] text-muted truncate" title={place}>{place || <span className="text-faint">—</span>}</td>
                      <td className="px-3 py-2"><StatusPill status={r.status} size="sm" /></td>
                      <td className="px-3 py-2 hidden md:table-cell text-right text-[12px] text-muted tabular truncate" title={fmtTime(r.collected_at)}>{timeAgo(r.collected_at)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </div>
        {/* Said once, under the list: a machine that is switched off still has a
            row, and that row is as old as the last time it reported. */}
        <p className="text-[11.5px] text-faint mt-2">{t('software.snapshotHint')}</p>
      </div>
    </Drawer>
  );
}

function SoftwareScreen({ navigate }) {
  const { can } = useAuth();
  const toast = useToast();
  const canSeeOrg = can('clients.view');
  const [q, setQ] = useState('');
  // Applications first: on any fleet the operating system's own parts outnumber
  // what somebody chose to install, and they are not what this tab is opened for.
  const [kind, setKind] = useState('application');
  const [osF, setOsF] = useState('all');
  const [versionsF, setVersionsF] = useState('all');
  const [clientId, setClientId] = useState('');
  const [siteId, setSiteId] = useState('');
  const [sort, setSort] = useState({ key: 'devices', dir: 'desc' });
  const [pageSize, setPageSize] = useState(() => Number(localStorage.getItem('rmm-software-page-size')) || 100);
  const [page, setPage] = useState(0);
  const [opened, setOpened] = useState(null);
  const [device, setDevice] = useState(null);
  useEffect(() => { try { localStorage.setItem('rmm-software-page-size', String(pageSize)); } catch (e) {} }, [pageSize]);

  const clientsQ = useQuery(['software-clients'], () => canSeeOrg ? api.listClients() : Promise.resolve({ clients: [] }), { invalidateOn: ['org'] });
  const sitesQ = useQuery(['software-sites'], () => canSeeOrg ? api.listSites() : Promise.resolve({ sites: [] }), { invalidateOn: ['org'] });
  // Do not expose cached organization labels after a permission change.
  const clients = canSeeOrg ? clientsQ.data?.clients || [] : [];
  const sites = canSeeOrg ? sitesQ.data?.sites || [] : [];
  const siteOpts = clientId ? sites.filter((s) => s.client_id === clientId) : [];

  // The client and the site choose whose devices are counted, and the server
  // does that counting: a device count cannot be narrowed after the fact.
  const scope = siteId ? { scope: 'site', id: siteId } : clientId ? { scope: 'client', id: clientId } : {};
  const listKey = [kind, scope.scope || '', scope.id || ''].join('|');
  // Each answer is kept with the question it answers. Choosing another client
  // while a catalog is still on its way starts a second request, and whichever
  // landed last would be what the table showed, under the newer filter. The
  // overtaken request never answers; until the current one does, the table
  // says it is loading instead of showing the previous client's rows.
  const asked = useRef(0);
  const listQ = useQuery(['software', listKey], () => {
    const mine = ++asked.current;
    return api.listSoftware({ kind, ...scope }).then((data) => (mine === asked.current ? { ...data, answers: listKey } : new Promise(() => {})));
  }, { invalidateOn: ['devices', 'org'] });
  const data = listQ.data && listQ.data.answers === listKey ? listQ.data : null;
  const loading = !data && !listQ.error;

  const apps = data?.software || [];
  const counts = data?.counts || {};
  const coverage = data?.coverage;
  // Devices in the scope whose inventory lists no software. They are in none of
  // the counts, and a catalog that kept quiet about them would read as "nothing
  // is installed there".
  const silent = coverage ? Math.max(0, coverage.devices - coverage.reporting) : 0;
  const needle = q.trim().toLowerCase();
  const filtered = sortSoftware(apps.filter((app) => softwareMatches(app, { needle, os: osF, multiple: versionsF === 'multiple', updates: versionsF === 'updates' })), sort.key, sort.dir);
  // Components are counted for the scope even while only applications are
  // listed, which is how an empty list can say where the rest went.
  const componentsAside = kind === 'application' ? counts.component || 0 : 0;

  // Page bounds follow the filtered set, as in Reports: searching from page 12
  // must not leave the viewer on an empty page.
  const pageCount = Math.max(1, Math.ceil(filtered.length / pageSize));
  const current = Math.min(page, pageCount - 1);
  useEffect(() => { setPage(0); }, [listKey, needle, osF, versionsF, sort.key, sort.dir, pageSize]);
  const pageRows = filtered.slice(current * pageSize, current * pageSize + pageSize);
  const firstShown = filtered.length ? current * pageSize + 1 : 0;
  const lastShown = Math.min(filtered.length, (current + 1) * pageSize);

  // A count is most useful largest first, a name from A; the second click on a
  // column turns it round.
  const sortBy = (key) => setSort((s) => ({
    key,
    dir: s.key === key ? (s.dir === 'asc' ? 'desc' : 'asc') : (key === 'devices' || key === 'versions' ? 'desc' : 'asc'),
  }));
  // A sortable header cell (a render helper, not a component, so the header
  // keeps its focus across renders).
  const sortTh = (k, label, className = 'px-3') => (
    <th key={k} className={cx('font-semibold py-2.5', className)} aria-sort={sort.key === k ? (sort.dir === 'asc' ? 'ascending' : 'descending') : 'none'}>
      <button type="button" onClick={() => sortBy(k)} className="inline-flex items-center gap-1 uppercase tracking-wide hover:text-ink">
        {label}{sort.key === k && <Icon name={sort.dir === 'asc' ? 'chevdown' : 'chevright'} size={11} className={sort.dir === 'asc' ? '' : '-rotate-90'} />}
      </button>
    </th>
  );

  const exportCSV = () => {
    if (!filtered.length) { toast?.info?.(t('rep.nothingToExport'), t('software.noMatch.msg')); return; }
    downloadText('software-' + new Date().toISOString().slice(0, 10) + '.csv', softwareCatalogCSV(filtered), 'text/csv');
    toast?.success?.(t('rep.csvDownloaded'), tn('rep.rowsExported', filtered.length));
  };

  const subtitle = !data ? t('common.loading')
    : [tn('software.appCount', counts.application || 0), tn('software.componentCount', counts.component || 0),
      tn('software.coverage', coverage?.devices || 0, { reporting: coverage?.reporting || 0 })].join(' · ');
  const showComponents = <Button variant="secondary" icon="package" onClick={() => setKind('all')}>{t('software.showComponents')}</Button>;

  return (
    <Page wide>
      <PageHeader title={t('title.software')} subtitle={subtitle} />

      <Card className="mb-4">
        <div className="flex flex-wrap items-center gap-2 p-2.5">
          <div className="relative flex-1 min-w-[220px]">
            <Icon name="search" size={15} className="absolute left-3 top-1/2 -translate-y-1/2 text-faint" />
            <input value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('software.searchPlaceholder')} className={cx(inputCls, 'pl-9')} />
          </div>
          <Select aria-label={t('software.col.kind')} title={t('software.kindHint')} value={kind} onChange={(e) => setKind(e.target.value)} className="w-auto min-w-[150px]">
            <option value="application">{t('software.kind.application')}</option>
            <option value="component">{t('software.kind.component')}</option>
            <option value="all">{t('software.kind.all')}</option>
          </Select>
          <Select aria-label={t('devices.col.os')} value={osF} onChange={(e) => setOsF(e.target.value)} className="w-auto min-w-[120px]">
            <option value="all">{t('devices.filter.allOs')}</option><option>Windows</option><option>macOS</option><option>Linux</option>
          </Select>
          <Select aria-label={t('software.col.versions')} value={versionsF} onChange={(e) => setVersionsF(e.target.value)} className="w-auto min-w-[150px]">
            <option value="all">{t('software.filter.anyVersions')}</option>
            <option value="multiple">{t('software.filter.multipleVersions')}</option>
            <option value="updates">{t('software.filter.updatesAvailable')}</option>
          </Select>
          {canSeeOrg && (
            <Select aria-label={t('devices.col.client')} value={clientId} onChange={(e) => { setClientId(e.target.value); setSiteId(''); }} className="w-auto min-w-[150px]">
              <option value="">{t('devices.filter.allClients')}</option>
              {clients.map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
            </Select>
          )}
          {/* A client with one site has nothing to choose between. */}
          {canSeeOrg && siteOpts.length > 1 && (
            <Select aria-label={t('devices.col.site')} value={siteId} onChange={(e) => setSiteId(e.target.value)} className="w-auto min-w-[140px]">
              <option value="">{t('rep.allSites')}</option>
              {siteOpts.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
            </Select>
          )}
          {/* Kept at the far edge, so it is in the same place whether or not the
              filters before it have wrapped onto a second line. */}
          <Button variant="secondary" icon="download" className="ml-auto" onClick={exportCSV} disabled={loading || !filtered.length}>{t('chat.downloadCsv')}</Button>
        </div>
      </Card>

      <Card className="overflow-hidden">
        <div className="flex items-center justify-between gap-3 px-4 min-h-11 border-b border-line">
          <div className="text-[12.5px] text-muted py-2 flex items-center gap-x-3 gap-y-1 flex-wrap">
            <span>{loading ? t('common.loading') : <>{t('rep.showing', { range: `${firstShown}–${lastShown}`, total: filtered.length })}{apps.length !== filtered.length ? ' ' + t('rep.filteredFrom', { n: apps.length }) : ''}</>}</span>
            {silent > 0 && (
              <span className="inline-flex items-center gap-1.5 text-warn" title={t('software.notReportingHint')}>
                <Icon name="info" size={13} />{tn('software.notReporting', silent)}
              </span>
            )}
          </div>
          <Tip label={t('action.refresh')}><Button size="icon" variant="ghost" icon="refresh" onClick={() => listQ.refetch()} /></Tip>
        </div>

        {listQ.error ? (
          <EmptyState icon="alert" title={t('software.loadFailed')} msg={listQ.error.message} />
        ) : loading ? (
          <div className="p-4 space-y-2">{Array.from({ length: 8 }).map((_, i) => <Skeleton key={i} className="h-7 w-full" />)}</div>
        ) : !apps.length ? (
          // Nothing is listed, and the reason matters: a scope whose machines
          // have reported nothing reads very differently from a Linux server
          // on which every package belongs to the distribution.
          componentsAside > 0
            ? <EmptyState icon="package" title={t('software.onlyComponents.title')} msg={t('software.onlyComponents.msg')} action={showComponents} />
            : <EmptyState icon="package" title={t('software.empty.title')} msg={t('software.empty.msg')} />
        ) : !filtered.length ? (
          <EmptyState icon="search" title={t('software.noMatch.title')}
            msg={componentsAside > 0 ? t('software.noMatch.components') : t('software.noMatch.msg')}
            action={componentsAside > 0 ? showComponents : undefined} />
        ) : (
          <div className="overflow-auto scroll-area max-h-[calc(100vh-340px)]">
            {/* Fixed columns: names and publishers are as long as their vendors
                made them, and a table sized by its content is pushed wider than
                the card by the first long one. Here every cell is cut to its
                column instead, so the counts stay on screen at any width. The
                widths hold the longest header of any language. Where the
                screen has no room for a column, what matters in it moves under
                the name: the publisher first, then — beside the navigation on
                a tablet, or on a phone — the mark for more than one version. */}
            <table className="w-full text-left table-fixed">
              <thead className="sticky top-0 z-10 bg-card">
                <tr className="text-[11px] uppercase tracking-wide text-faint border-b border-line">
                  {sortTh('name', t('rep.col.name'), 'px-4')}
                  {sortTh('publisher', t('software.col.publisher'), 'px-3 hidden xl:table-cell w-[24%]')}
                  {sortTh('devices', t('nav.devices'), 'px-3 w-[136px]')}
                  {sortTh('versions', t('software.col.versions'), 'px-3 hidden lg:table-cell w-[38%] xl:w-[28%]')}
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {pageRows.map((app) => {
                  const known = softwareKnownVersions(app);
                  // Two versions of one application is the reason to look at
                  // this tab at all, so it is the one thing in colour.
                  const drift = (className) => known.length > 1 &&
                    <span className={cx('shrink-0 rounded-md bg-warnsoft text-warn text-[10.5px] font-medium px-1.5 py-0.5', className)}>{tn('software.versionCount', known.length)}</span>;
                  return (
                    <tr key={softwareKey(app)} onClick={() => setOpened(app)} className="cursor-pointer hover:bg-white/[0.02] transition group">
                      <td className="px-4 py-2.5">
                        <div className="flex items-center gap-2 min-w-0">
                          {/* A button with no handler of its own: Enter on it is a
                              click, and the click reaches the row like any other. */}
                          <button type="button" title={app.name} className="min-w-0 truncate text-left text-[13px] font-medium text-ink group-hover:text-brandhi transition-colors">{app.name}</button>
                          {kind === 'all' && app.kind === 'component' && <span className="shrink-0 rounded-md bg-elevated border border-line text-[10.5px] text-muted px-1.5 py-0.5">{t('software.kindLabel.component')}</span>}
                        </div>
                        <div className="xl:hidden flex items-center gap-2 min-w-0">
                          {app.publisher && <span className="min-w-0 truncate text-[11.5px] text-faint">{app.publisher}</span>}
                          {drift('lg:hidden')}
                        </div>
                      </td>
                      <td className="px-3 py-2.5 hidden xl:table-cell text-[12.5px] text-muted truncate" title={app.publisher}>{app.publisher || <span className="text-faint">—</span>}</td>
                      <td className="px-3 py-2.5">
                        {/* The count, and beside it where those devices are. */}
                        <div className="flex items-center gap-2.5">
                          <span className="text-[13px] text-ink tabular">{app.devices}</span>
                          <span className="flex items-center gap-1.5 text-faint">{softwareFamilies(app).map((family) => <span key={family} title={family} className="inline-flex"><OsIcon os={family} size={15} /></span>)}</span>
                        </div>
                      </td>
                      <td className="px-3 py-2.5 hidden lg:table-cell">
                        <div className="flex items-center gap-2 min-w-0">
                          {known.length ? <span className="mono text-[12px] text-muted truncate" title={known[0].version}>{known[0].version}</span> : <span className="text-faint">—</span>}
                          {drift()}
                          {app.outdated > 0 && <span className="shrink-0 rounded-md bg-brandsoft text-brandhi text-[10.5px] font-medium px-1.5 py-0.5" title={t('software.channels.policyHint')}>{tn('software.updatesCount', app.outdated)}</span>}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        {!loading && !listQ.error && filtered.length > 0 && (
          <div className="flex items-center justify-between gap-3 px-4 h-11 border-t border-line">
            <div className="flex items-center gap-2 text-[12px] text-muted">
              <span>{t('rep.rowsPerPage')}</span>
              <Select value={String(pageSize)} onChange={(e) => setPageSize(Number(e.target.value) || 100)} className="h-7 w-[84px] text-[12px]">
                {[50, 100, 250, 500].map((n) => <option key={n} value={String(n)}>{n}</option>)}
              </Select>
              <span className="text-faint hidden sm:inline">{t('rep.csvAll', { n: filtered.length })}</span>
            </div>
            <div className="flex items-center gap-1.5 text-[12px] text-muted">
              <Button size="icon" variant="ghost" icon="chevleft" disabled={current === 0} onClick={() => setPage(current - 1)} title={t('rep.prevPage')} />
              <span className="tabular px-1">{t('audit.pageOf', { page: current + 1, pages: pageCount })}</span>
              <Button size="icon" variant="ghost" icon="chevright" disabled={current >= pageCount - 1} onClick={() => setPage(current + 1)} title={t('rep.nextPage')} />
            </div>
          </div>
        )}
      </Card>

      {opened && (
        <SoftwareDetail key={softwareKey(opened)} app={opened} scope={scope} hidden={!!device}
          onClose={() => setOpened(null)} onOpenDevice={can('devices.view') ? setDevice : undefined} />
      )}
      {/* Mounted only for a device that was opened: the panel loads the device,
          its remote capabilities and the instance settings as soon as it exists,
          and most visits to this tab never open one. */}
      {device && <DeviceDetail id={device} onClose={() => setDevice(null)} navigate={navigate} sites={sites} clients={clients} />}
    </Page>
  );
}

window.SoftwareScreen = SoftwareScreen;

// Which view a device's Software tab opens on is a choice each person makes
// once, kept in this browser: "Needs update" unless they turned that off.
const DEVICE_SOFTWARE_DEFAULT_KEY = 'rmm-device-software-updates-first';
function deviceSoftwareOpensOnUpdates() {
  try { return localStorage.getItem(DEVICE_SOFTWARE_DEFAULT_KEY) !== 'false'; } catch (e) { return true; }
}

// The managers whose updates a software job applies. apt and dnf packages are
// the operating system's, and are updated through its patches.
const SOFTWARE_UPDATABLE = ['winget', 'brew-cask'];
const DEVICE_UPDATE_STATUS = { approved: 'text-brandhi', installing: 'text-brandhi', installed: 'text-ok', failed: 'text-bad', excluded: 'text-faint' };

// DeviceSoftware is the Software tab of one device: what its package manager
// manages there, updating any of it now, and installing something new. An
// update is that application's patch, approved for this device and installed
// at once; an install is a job, which waits for approval like any other unless
// the instance lets this person run it straight away.
function DeviceSoftware({ device }) {
  const { can } = useAuth();
  const toast = useToast();
  const canUpdate = can('patches.manage');
  const canInstall = can('jobs.create');
  const swQ = useQuery(['device-software', device.id], () => api.deviceSoftware(device.id), { poll: 15000, invalidateOn: ['devices', 'jobs'] });
  const cfgQ = useQuery(['config'], () => canInstall ? api.getConfig() : Promise.resolve(null), {});
  const cfgJobs = cfgQ.data?.jobs;
  const canDirect = can('jobs.manage') && can('settings.manage') && !!(cfgJobs ? cfgJobs.allow_unapproved : cfgQ.data?.server?.allow_unapproved_jobs);
  const [busy, setBusy] = useState('');
  const [libraryPick, setLibraryPick] = useState('');
  const sources = SOFTWARE_SOURCE_MANAGERS.filter(([, os]) => os === device.os).map(([m]) => m);
  const [other, setOther] = useState({ manager: sources[0] || '', packageId: '' });
  const [runNow, setRunNow] = useState(false);
  const [updatesFirst, setUpdatesFirst] = useState(deviceSoftwareOpensOnUpdates);
  const [onlyUpdates, setOnlyUpdates] = useState(updatesFirst);
  const rememberDefault = (on) => {
    setUpdatesFirst(on);
    try { localStorage.setItem(DEVICE_SOFTWARE_DEFAULT_KEY, on ? 'true' : 'false'); } catch (e) {}
  };

  const data = swQ.data;
  const packages = data?.packages || [];
  const installable = data?.installable || [];
  const updatable = (p) => !!p.available_version && SOFTWARE_UPDATABLE.includes(p.manager);
  const pending = (p) => p.update_status === 'approved' || p.update_status === 'installing';
  const offered = packages.filter((p) => updatable(p) && !pending(p));
  // Needs update: an update is offered, or the last attempt failed.
  const needsUpdate = packages.filter((p) => p.available_version || p.update_status === 'failed');
  const shown = onlyUpdates ? needsUpdate : packages;

  const update = async (identifiers) => {
    setBusy('update');
    try {
      await api.updateDeviceSoftware(device.id, identifiers);
      toast?.success?.(t('dsw.updateStarted'), tn('dsw.updateStartedMsg', identifiers.length));
      swQ.refetch();
    } catch (e) { toast?.error?.(t('common.failed'), e.message); } finally { setBusy(''); }
  };
  const scan = async () => {
    setBusy('scan');
    try {
      const res = await api.scanSoftware([device.id]);
      const failed = Object.values(res.failed || {})[0];
      if (failed) toast?.error?.(t('common.failed'), failed);
      else toast?.success?.(t('dsw.scanStarted'));
      swQ.refetch();
    } catch (e) { toast?.error?.(t('common.failed'), e.message); } finally { setBusy(''); }
  };
  const install = async (pkg) => {
    setBusy('install');
    const direct = canDirect && runNow;
    try {
      await api.installDeviceSoftware(device.id, { ...pkg, runNow: direct });
      if (direct) toast?.success?.(t('dsw.install.started'), t('run.runningOn', { host: device.hostname }));
      else toast?.success?.(t('dsw.install.proposed'), t('software.missing.proposedHint'));
      setLibraryPick(''); setOther((o) => ({ ...o, packageId: '' }));
    } catch (e) { toast?.error?.(t('common.failed'), e.message); } finally { setBusy(''); }
  };
  const picked = installable.find((p) => p.name + '\u0000' + p.publisher === libraryPick);

  if (swQ.error) return <EmptyState icon="alert" title={t('software.loadFailed')} msg={swQ.error.message} />;
  if (!data) return <div className="space-y-2">{Array.from({ length: 6 }).map((_, i) => <Skeleton key={i} className="h-7 w-full" />)}</div>;

  const scanLine = data.scanning ? t('dsw.scanning')
    : data.unavailable ? t('dsw.unavailable', { reason: data.unavailable })
    : data.scanned_at ? t('dsw.scanned', { ago: timeAgo(data.scanned_at) })
    : t('dsw.neverScanned');

  return (
    <div className="space-y-5">
      <div className="flex items-center gap-3 flex-wrap">
        <div role="group" aria-label={t('dsw.filter.label')} className="inline-flex rounded-lg border border-line bg-card p-0.5">
          {[[true, t('dsw.filter.updates'), needsUpdate.length], [false, t('dsw.filter.all'), packages.length]].map(([value, label, count]) => (
            <button key={String(value)} type="button" aria-pressed={onlyUpdates === value} onClick={() => setOnlyUpdates(value)}
              className={cx('px-2.5 py-1 rounded-md text-[12px] transition-colors', onlyUpdates === value ? 'bg-brandsoft text-ink' : 'text-muted hover:text-ink')}>
              {label} <span className="tabular text-faint">{count}</span>
            </button>
          ))}
        </div>
        <label className="inline-flex items-center gap-2 cursor-pointer select-none text-[12px] text-muted" title={t('dsw.filter.defaultHint')}>
          <Toggle checked={updatesFirst} onChange={rememberDefault} />
          {t('dsw.filter.default')}
        </label>
      </div>

      <div className="flex items-center gap-2 flex-wrap">
        <span className={cx('text-[12.5px]', data.unavailable ? 'text-warn' : 'text-muted')} title={data.scanned_at ? fmtTime(data.scanned_at) : undefined}>{scanLine}</span>
        <div className="flex-1" />
        {canUpdate && <Button size="sm" variant="secondary" icon="refresh" loading={busy === 'scan'} disabled={!!busy || data.scanning} onClick={scan}>{t('dsw.scanNow')}</Button>}
        {canUpdate && offered.length > 0 && <Button size="sm" icon="download" loading={busy === 'update'} disabled={!!busy} onClick={() => update(offered.map((p) => p.identifier))}>{tn('dsw.updateAll', offered.length)}</Button>}
      </div>

      <div className="rounded-xl border border-line bg-card overflow-hidden">
        {!packages.length ? <EmptyState icon="package" title={t('dsw.empty.title')} msg={t('dsw.empty.msg')} />
          : !shown.length ? <EmptyState icon="check" title={t('dsw.noUpdates.title')} msg={t('dsw.noUpdates.msg')}
              action={<Button size="sm" variant="secondary" onClick={() => setOnlyUpdates(false)}>{t('dsw.filter.showAll')}</Button>} /> : (
          <table className="w-full text-left table-fixed">
            <thead>
              <tr className="text-[11px] uppercase tracking-wide text-faint border-b border-line">
                <th className="font-semibold px-3 py-2">{t('rep.col.name')}</th>
                <th className="font-semibold px-3 py-2 hidden md:table-cell w-[32%]">{t('dsw.col.package')}</th>
                <th className="font-semibold px-3 py-2 w-[24%]">{t('rep.col.version')}</th>
                <th className="font-semibold px-3 py-2 w-[150px] text-right">{t('dsw.col.update')}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-line">
              {shown.map((p) => (
                <tr key={p.identifier}>
                  <td className="px-3 py-2">
                    <div className="truncate text-[13px] text-ink" title={p.name}>{p.name}</div>
                    <div className="md:hidden truncate text-[11.5px] text-faint mono">{p.package_id}</div>
                    {p.update_status === 'failed' && p.update_error && <div className="text-[11.5px] text-bad break-words">{p.update_error}</div>}
                    {p.update_status === 'installing' && p.update_error === 'fix:install-type' && <div className="text-[11.5px] text-muted">{t('dsw.fixingInstallType')}</div>}
                  </td>
                  <td className="px-3 py-2 hidden md:table-cell">
                    <div className="truncate text-[12px] text-muted mono" title={p.package_id}>{p.package_id}</div>
                    <div className="text-[11px] text-faint">{SOFTWARE_MANAGERS[p.manager] || p.manager}</div>
                  </td>
                  <td className="px-3 py-2 text-[12px]">
                    <div className="truncate mono text-muted" title={p.installed_version}>{softwareVersionLabel(p.installed_version)}</div>
                    {p.available_version && <div className="truncate text-[11px] text-brandhi" title={p.available_version}>{t('software.updateTo', { version: p.available_version })}</div>}
                  </td>
                  <td className="px-3 py-2 text-right">
                    {pending(p) || (p.update_status && p.update_status !== 'missing' && !updatable(p))
                      ? <span className={cx('text-[11.5px]', DEVICE_UPDATE_STATUS[p.update_status] || 'text-muted')}>{tEnum('dsw.status', p.update_status)}</span>
                      : updatable(p) ? (
                        <div className="flex items-center justify-end gap-2">
                          {p.update_status === 'failed' && <span className="text-[11.5px] text-bad truncate" title={p.update_error}>{tEnum('dsw.status', 'failed')}</span>}
                          {canUpdate && <Button size="sm" variant="secondary" disabled={!!busy} onClick={() => update([p.identifier])}>{t('dsw.update')}</Button>}
                        </div>
                      )
                      : p.available_version ? <span className="text-[11.5px] text-faint">{t('dsw.viaPatches')}</span>
                      : <span className="text-[11.5px] text-ok">{t('software.channels.current')}</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {canInstall && (
        <section>
          <h3 className="text-[12px] font-semibold uppercase tracking-wide text-faint mb-2">{t('dsw.install.title')}</h3>
          {!sources.length ? <p className="text-[12.5px] text-muted">{t('dsw.install.unsupported')}</p> : (
            <div className="rounded-xl border border-line bg-card p-3 space-y-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="w-[150px] shrink-0 text-[12.5px] text-muted">{t('dsw.install.fromLibrary')}</span>
                <Select aria-label={t('dsw.install.fromLibrary')} value={libraryPick} onChange={(e) => setLibraryPick(e.target.value)} className="flex-1 min-w-[200px]">
                  <option value="">{installable.length ? t('dsw.install.pick') : t('dsw.install.libraryEmpty')}</option>
                  {installable.map((p) => <option key={p.name + '\u0000' + p.publisher} value={p.name + '\u0000' + p.publisher}>{p.name + (p.publisher ? ' · ' + p.publisher : '')}</option>)}
                </Select>
                <Button size="sm" icon="download" disabled={!picked || !!busy} loading={busy === 'install' && !!picked}
                  onClick={() => install({ manager: picked.manager, packageId: picked.package_id, name: picked.name })}>{t('software.missing.install')}</Button>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <span className="w-[150px] shrink-0 text-[12.5px] text-muted">{t('dsw.install.other')}</span>
                {sources.length > 1 && (
                  <Select aria-label={t('software.library.manager')} value={other.manager} onChange={(e) => setOther({ ...other, manager: e.target.value })} className="w-auto min-w-[110px]">
                    {sources.map((m) => <option key={m} value={m}>{SOFTWARE_MANAGERS[m]}</option>)}
                  </Select>
                )}
                {sources.length === 1 && <span className="text-[12.5px] text-ink">{SOFTWARE_MANAGERS[sources[0]]}</span>}
                <input aria-label={t('software.library.packageId')} placeholder={t('software.library.packageId')} value={other.packageId}
                  onChange={(e) => setOther({ ...other, packageId: e.target.value })} className={cx(inputCls, 'flex-1 min-w-[180px] mono')} />
                <Button size="sm" variant="secondary" icon="download" disabled={!other.packageId.trim() || !!busy}
                  onClick={() => install({ manager: other.manager, packageId: other.packageId.trim() })}>{t('software.missing.install')}</Button>
              </div>
              <p className="text-[11.5px] text-faint">{t('dsw.install.hint')}</p>
              {canDirect && (
                <label className="flex items-center gap-2.5 cursor-pointer select-none">
                  <input type="checkbox" checked={runNow} onChange={(e) => setRunNow(e.target.checked)} className="h-4 w-4 accent-bad" />
                  <span className="text-[12.5px] text-ink">{t('run.immediately')}</span>
                  <span className="text-[11.5px] text-faint">{t('run.immediatelyHint')}</span>
                </label>
              )}
            </div>
          )}
        </section>
      )}
    </div>
  );
}

window.DeviceSoftware = DeviceSoftware;
