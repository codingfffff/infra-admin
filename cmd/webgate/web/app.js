const checkLabels = {unknown:'미확인',pending:'확인 중',ok:'접속 가능',error:'접속 실패',auth_failed:'인증 실패',key_changed:'서버 키 변경',timeout:'시간 초과',refused:'연결 거부',dns_failed:'DNS 실패'};
const checkAdvice = {
  dns_failed:'웹 서버에서 등록한 DNS 이름을 해석할 수 있는지 확인하세요.',
  timeout:'웹 서버에서 VM으로 가는 네트워크 경로와 방화벽을 확인하세요.',
  refused:'VM의 SSH 서비스가 실행 중인지, 등록한 포트에서 수신 중인지 확인하세요.',
  auth_failed:'등록된 기본 SSH 계정과 비밀번호를 확인하세요.',
  key_changed:'서버 담당자에게 SSH 호스트 키가 바뀌었는지 확인하세요. 정상적인 변경이면 관리자가 상세 화면에서 서버 키를 초기화할 수 있습니다.',
  error:'등록 주소와 SSH 서비스 상태를 확인하세요.'
};
let activityEvents = [];
const byId = id => document.getElementById(id);
const state = { vms: [], groups: [], group: '', editId: '', terminal: null, checks: null, document: null, role: '', users: [] };
const ungrouped = '미분류';
const loginForm = byId('login-form');
const setupForm = byId('setup-form');
const signupForm = byId('signup-form');
const passwordForm = byId('password-form');
const userSelect = byId('settings-user');
const vmForm = byId('vm-form');
const vmDialog = byId('vm-dialog');
const hostImportDialog = byId('host-import-dialog');
const hostCandidates = byId('host-candidates');
const hostImportNext = byId('host-import-next');
const groupDialog = byId('group-dialog');
const groupForm = byId('group-form');
const groupManagement = byId('group-management');
const manageGroups = byId('manage-groups');
const terminalDialog = byId('terminal-dialog');
const tagFilter = byId('tag-filter');
const search = byId('search');
const hostsText = byId('hosts-text');
const passwordToggleTemplate = byId('password-toggle-template');
let checkTimer;
let checkRequest = 0;
let checkPending = '';
let hostsTimer;
let hostImportRequest;
let importEntries = [];
let vmMutationPending = false;

for (const input of document.querySelectorAll('input[type="password"]')) {
  const row = element('div', '', 'password-input');
  const toggle = passwordToggleTemplate.content.firstElementChild.cloneNode(true);
  const setVisible = visible => {
    input.type = visible ? 'text' : 'password';
    toggle.setAttribute('aria-pressed', String(visible));
  };
  toggle.addEventListener('click', () => setVisible(input.type === 'password'));
  toggle.setAttribute('aria-label', input.labels[0].textContent + ' 표시');
  toggle.setAttribute('aria-controls', input.id);
  setVisible(false);
  input.before(row);
  row.append(input, toggle);
  input.form.addEventListener('reset', () => setVisible(false));
}

function showMessage(id, message) {
  const element = byId(id);
  element.textContent = message;
  element.hidden = !message;
}

async function api(route, options = {}) {
  const response = await fetch('/api/' + route, {
    method: options.method || 'GET',
    headers: options.body ? { 'Content-Type': 'application/json' } : {},
    body: options.body ? JSON.stringify(options.body) : undefined,
    signal: options.signal,
  });
  if (response.status === 204) return;
  const data = await response.json();
  if (!response.ok) {
    const error = new Error(data.error || '요청을 처리하지 못했습니다.');
    error.status = response.status;
    throw error;
  }
  return data;
}

function showLogin(message = '') {
  clearTimeout(checkTimer);
  checkRequest++;
  checkPending = '';
  state.checks = null;
  showMessage('check-error', '');
  clearInterval(hostsTimer);
  activityEvents=[];
  byId('activity-search').value='';byId('activity-channel').value='';byId('active-only').checked=false;
  byId('activity-rows').replaceChildren();
  byId('space-filter').replaceChildren();
  byId('filter-failed').setAttribute('aria-pressed','false');
  if(byId("detail-dialog").open) byId("detail-dialog").close();
  if (vmDialog.open) vmDialog.close();
  if (hostImportDialog.open) hostImportDialog.close();
  if (groupDialog.open) groupDialog.close();
  if (terminalDialog.open) terminalDialog.close();
  const username = loginForm.elements.username.value;
  loginForm.reset();
  loginForm.elements.username.value = username;
  passwordForm.reset();
  state.role = '';
  state.users = [];
  state.groups = [];
  showGroupManagement(false);
  userSelect.replaceChildren();
  byId('user-details').textContent = '';
  byId('vm-grants').replaceChildren();
  byId('workspace').hidden = true;
  byId('login').hidden = false;
  setupForm.hidden = true;
  signupForm.hidden = true;
  loginForm.hidden = false;
  showMessage('login-message', '');
  showMessage('login-error', message);
  (loginForm.elements.username.value ? loginForm.elements.password : loginForm.elements.username).focus();
}

function showSetup() {
  byId('login').hidden = false;
  byId('workspace').hidden = true;
  loginForm.hidden = true;
  signupForm.hidden = true;
  setupForm.hidden = false;
  setupForm.elements.username.focus();
}

function handleError(id, error) {
  if (error.status === 401) showLogin(error.message);
  else showMessage(id, error.message);
}

async function loadWorkspace() {
  state.role = (await api('session')).role;
  byId('login').hidden = true;
  byId('workspace').hidden = false;
  await refresh();
  showSection();
  await updateChecks();
  if (!state.role) return;
  clearInterval(hostsTimer);
  hostsTimer = setInterval(() => {
    if (!byId('activity-page').hidden) loadActivity().catch(e=>handleError('activity-error',e));
    if (!byId('vm-page').hidden && !state.checks?.running) updateChecks();
    if (!byId('hosts-page').hidden && !hostsDirty()) loadHosts().catch(error => handleError('hosts-message', error));
  }, 5000);
}

loginForm.addEventListener('submit', async event => {
  event.preventDefault();
  const submit = loginForm.querySelector('[type=submit]');
  submit.disabled = true;
  showMessage('login-error', '');
  try {
    await api('login', { method: 'POST', body: {
      username: loginForm.elements.username.value, password: loginForm.elements.password.value,
    } });
    loginForm.elements.password.value = '';
    await loadWorkspace();
  } catch (error) {
    showLogin(error.message);
  } finally {
    submit.disabled = false;
  }
});

setupForm.addEventListener('submit', async event => {
  event.preventDefault();
  const username = setupForm.elements.username.value;
  const password = setupForm.elements.password.value;
  if (password !== setupForm.elements.confirm.value) {
    showMessage('setup-error', '비밀번호 확인이 일치하지 않습니다.');
    return;
  }
  const submit = setupForm.querySelector('[type=submit]');
  submit.disabled = true;
  showMessage('setup-error', '');
  try {
    await api('setup', { method: 'POST', body: { username, password } });
    setupForm.reset();
    await loadWorkspace();
  } catch (error) {
    if (error.status === 409) showLogin(error.message);
    else showMessage('setup-error', error.message);
  } finally {
    submit.disabled = false;
  }
});

byId('open-signup').addEventListener('click', () => {
  const username = loginForm.elements.username.value;
  loginForm.reset();
  loginForm.elements.username.value = username;
  loginForm.hidden = true;
  signupForm.hidden = false;
  showMessage('signup-error', '');
  signupForm.elements.name.focus();
});
byId('back-to-login').addEventListener('click', () => {
  signupForm.reset();
  showLogin();
});
signupForm.addEventListener('submit', async event => {
  event.preventDefault();
  const input = Object.fromEntries(new FormData(signupForm));
  if (input.password !== input.confirm) {
    showMessage('signup-error', '비밀번호 확인이 일치하지 않습니다.');
    return;
  }
  delete input.confirm;
  const submit = signupForm.querySelector('[type=submit]');
  submit.disabled = true;
  showMessage('signup-error', '');
  try {
    await api('signup', { method: 'POST', body: input });
    signupForm.reset();
    loginForm.elements.username.value = input.username;
    showLogin();
    showMessage('login-message', '가입했습니다. 관리자가 허용한 VM에 접속할 수 있습니다.');
  } catch (error) {
    showMessage('signup-error', error.message);
  } finally {
    submit.disabled = false;
  }
});

passwordForm.addEventListener('submit', async event => {
  event.preventDefault();
  const currentPassword = passwordForm.elements.currentPassword.value;
  const newPassword = passwordForm.elements.newPassword.value;
  if (newPassword !== passwordForm.elements.confirm.value) {
    showMessage('password-error', '새 비밀번호 확인이 일치하지 않습니다.');
    return;
  }
  const submit = passwordForm.querySelector('[type=submit]');
  submit.disabled = true;
  showMessage('password-error', '');
  try {
    await api('account/password', { method: 'PUT', body: { currentPassword, newPassword } });
    passwordForm.reset();
    showMessage('account-message', '비밀번호를 변경했습니다.');
  } catch (error) {
    showMessage('password-error', error.message);
  } finally {
    submit.disabled = false;
  }
});

byId('logout').addEventListener('click', async () => {
  try {
    await api('logout', { method: 'POST' });
    state.group = '';
    state.document = null;
    search.value = '';
    tagFilter.value = '';
    showLogin();
  } catch (error) {
    handleError('page-error', error);
  }
});

async function refresh() {
  [state.vms, state.groups] = await Promise.all([api('vms'), state.role === 'admin' ? api('groups') : []]);
  state.vms.sort((a, b) => a.group.localeCompare(b.group, 'ko') || a.alias.localeCompare(b.alias));
  showMessage('page-error', '');
  render();
}

function element(tag, text, className = '') {
  const item = document.createElement(tag);
  item.textContent = text;
  if (className) item.className = className;
  return item;
}

function action(text, click) {
  const button = element('button', text);
  button.type = 'button';
  button.addEventListener('click', click);
  return button;
}

function render() {
  const spaces = byId('space-filter');
  const chosen = spaces.value;
  const names = [...new Set(state.vms.map(vm => vm.workspace || '기본'))].sort();
  spaces.replaceChildren(new Option('모든 작업 공간', ''), ...names.map(name => new Option(name)));
  spaces.value = names.includes(chosen) ? chosen : '';
  const scoped = state.vms.filter(vm => !spaces.value || (vm.workspace || '기본') === spaces.value);
  const counts = new Map((spaces.value ? [] : state.groups).map(group => [group, 0]));
  const tags = new Set();
  for (const vm of scoped) {
    counts.set(vm.group, (counts.get(vm.group) || 0) + 1);
    for (const tag of vm.tags) tags.add(tag);
  }
  if (!counts.has(state.group)) state.group = '';
  const groups = byId('groups');
  groups.replaceChildren();
  const sortedGroups = Array.from(counts.keys()).sort((a, b) => a.localeCompare(b, 'ko'));
  for (const group of ['', ...sortedGroups]) {
    const button = action('', () => { state.group = group; render(); });
    button.append(element('span', group || '전체 VM'), element('span', group ? counts.get(group) : scoped.length));
    button.setAttribute('aria-pressed', String(group === state.group));
    groups.append(button);
  }
  const options = byId('group-options');
  const selectedGroup = options.value;
  options.replaceChildren(new Option(ungrouped), ...[...new Set([...state.groups,...sortedGroups])].filter(group => group !== ungrouped).map(group => new Option(group)));
  options.value = [...options.options].some(option=>option.value===selectedGroup) ? selectedGroup : ungrouped;
  const managedGroups = sortedGroups.filter(group => state.groups.includes(group));
  byId('group-rows').replaceChildren(...managedGroups.map(group => {
    const row = element('tr');
    const actions = element('td');
    const edit = action('편집', () => openGroupEditor(group));
    const remove = action('삭제', event => deleteGroup(group, event.currentTarget));
    edit.setAttribute('aria-label', group + ' 그룹 편집');
    remove.className = 'danger';
    remove.setAttribute('aria-label', group + ' 그룹 삭제');
    const buttons = element('div', '', 'row-actions');
    buttons.append(edit, remove);
    actions.append(buttons);
    row.append(element('td', group), element('td', counts.get(group)), actions);
    return row;
  }));
  byId('groups-table').hidden = managedGroups.length === 0;
  byId('groups-empty').hidden = managedGroups.length !== 0;
  const currentTag = tagFilter.value;
  tagFilter.replaceChildren(new Option('모든 태그', ''), ...Array.from(tags).sort().map(tag => new Option(tag, tag)));
  tagFilter.value = tags.has(currentTag) ? currentTag : '';

  const query = search.value.trim().toLocaleLowerCase();
  const visible = scoped.filter(vm => (!state.group || vm.group === state.group)
    && (byId('filter-failed').getAttribute('aria-pressed')!=='true' || Object.hasOwn(checkAdvice,state.checks?.vms?.[vm.id]?.status))
    && (!tagFilter.value || vm.tags.includes(tagFilter.value))
    && [vm.alias, vm.address, vm.username, vm.group, vm.owner || '', vm.workspace || '기본', ...vm.tags].some(value => value.toLocaleLowerCase().includes(query)));
  const order = byId('vm-sort').value;
  if (order !== 'group') {
    const priority = vm => Number(Object.hasOwn(checkAdvice,state.checks?.vms?.[vm.id]?.status));
    visible.sort((a,b) => (order === 'failure' ? priority(b)-priority(a) : 0) || a.alias.localeCompare(b.alias,'ko',{numeric:true}));
  }
  byId('reset-filters').hidden = !(query || state.group || spaces.value || tagFilter.value || byId('filter-failed').getAttribute('aria-pressed')==='true');
  byId('summary').textContent = (state.group ? state.group + ' · ' : '') + visible.length + '개 VM';
  byId('vms').replaceChildren(...visible.map(vmRow));
  byId('inventory-table').hidden = visible.length === 0;
  const noVMs = state.role === 'admin' ? '등록된 VM이 없습니다.' : '접속 권한이 부여된 VM이 없습니다.';
  const groupEmpty = state.group && counts.get(state.group) === 0;
  showMessage('empty', visible.length ? '' : groupEmpty ? '이 그룹에 등록된 VM이 없습니다.' : state.vms.length ? '검색 조건에 맞는 VM이 없습니다.' : noVMs);
  const statuses = scoped.map(vm => state.checks?.vms?.[vm.id]).filter(Boolean);
  const complete = statuses.filter(check => check.status !== 'pending');
  const passed = complete.filter(check => check.status === 'ok').length;
  byId('metric-total').textContent=scoped.length;
  byId('metric-ok').textContent=passed;
  byId('metric-fail').textContent=complete.length-passed;
  const run = state.checks?.running;
  byId('check-vms').disabled = !state.vms.length || checkPending === 'POST' || Boolean(run);
  byId('check-vms').textContent = run ? '확인 중…' : '전체 연결 확인';
  showMessage('check-summary', statuses.length
    ? '확인 ' + complete.length + '/' + statuses.length + ' · 접속 가능 ' + passed + ' · 실패 ' + (complete.length - passed) : '');
}

function vmRow(vm) {
  const row = document.createElement('tr');
  row.setAttribute('role', 'row');
  const address = vm.address.includes(':') ? '[' + vm.address + ']' : vm.address;
  const tagCell = document.createElement('td');
  tagCell.append(...vm.tags.map(tag => element('span', tag, 'tag')));
  const cell = document.createElement('td');
  const actions = element('div', '', 'row-actions');
  const terminal = action('터미널 열기', () => openTerminal(vm));
  actions.append(action('상세',()=>showDetail(vm)),terminal);
  if (state.role === 'admin') actions.append(action('편집', () => openEditor(vm)));
  cell.append(actions);
  const check = state.checks?.vms?.[vm.id];
  const status = check?.status || 'unknown';
  const statusLabel = checkLabels[status] || checkLabels.unknown;
  const badge = element('span', statusLabel, 'check-status check-' + status);
  if (check?.checkedAt) badge.title = new Date(check.checkedAt).toLocaleString('ko-KR');
  const statusCell = document.createElement('td');
  statusCell.append(badge);
  row.append(element('td', vm.alias), element('td', vm.username + '@' + address + ':' + vm.port, 'address'),
    element('td', vm.group), tagCell, statusCell, cell);
  for (const column of row.cells) column.setAttribute('role', 'cell');
  return row;
}

async function updateChecks(start = false) {
  if (checkPending === 'POST' || (checkPending && !start)) return;
  clearTimeout(checkTimer);
  const request = ++checkRequest;
  checkPending = start ? 'POST' : 'GET';
  if (start) byId('check-vms').disabled = true;
  try {
    const report = await api('vms/check', { method: checkPending });
    if (request !== checkRequest) return;
    state.checks = report;
    showMessage('check-error', '');
  } catch (error) {
    if (request === checkRequest) handleError('check-error', error);
  } finally {
    if (request === checkRequest) {
      checkPending = '';
      render();
      if (state.checks?.running) checkTimer = setTimeout(updateChecks, 900);
    }
  }
}

byId('check-vms').addEventListener('click', () => updateChecks(true));

function showSection() {
  const admin = state.role === 'admin';
  const hosts = location.hash === '#hosts' && admin;
  const settings = location.hash === '#settings';
  const activity=admin && location.hash==='#activity';
  byId('activity-nav').hidden=!admin;
  byId('activity-nav').setAttribute('aria-current',activity?'page':'false');
  byId('activity-page').hidden=!activity;
  if(activity) loadActivity().catch(e=>handleError('activity-error',e));
  const vms = !hosts && !settings && !activity;
  if (!settings && !byId('settings-page').hidden) passwordForm.reset();
  byId('hosts-page').hidden = !hosts;
  byId('settings-page').hidden = !settings;
  byId('vm-page').hidden = !vms;
  byId('group-nav').hidden = !vms;
  byId('hosts-nav').hidden = !admin;
  manageGroups.hidden = !admin;
  if (!vms || !admin) showGroupManagement(false);
  else if (location.hash === '#groups') showGroupManagement(true);
  byId('new-vm').hidden = !admin;
  byId('open-host-import').hidden = !admin;
  byId('user-settings').hidden = !admin;
  byId('hosts-nav').setAttribute('aria-current', hosts ? 'page' : 'false');
  byId('settings-nav').setAttribute('aria-current', settings ? 'page' : 'false');
  byId('vm-nav').setAttribute('aria-current', vms ? 'page' : 'false');
  if (hosts && !byId('workspace').hidden && !hostsDirty()) {
    loadHosts().catch(error => handleError('hosts-message', error));
  }
  if (settings && admin && !byId('workspace').hidden) {
    loadUsers().catch(error => handleError('users-error', error));
  }
}

async function loadUsers() {
  const selected = userSelect.value;
  const users = await api('admin/users');
  if (state.role !== 'admin') return;
  state.users = users;
  userSelect.replaceChildren(...users.map(user => new Option(user.name + ' (' + user.username + ')', user.username)));
  if (users.some(user => user.username === selected)) userSelect.value = selected;
  byId('users-empty').hidden = users.length !== 0;
  byId('grants-form').hidden = users.length === 0;
  renderGrants();
}

function renderGrants() {
  const user = state.users.find(item => item.username === userSelect.value);
  const list = byId('vm-grants');
  list.replaceChildren();
  if (!user) return;
  byId('user-details').textContent = user.organization + ' · ' + user.phone;
  if (!state.vms.length) {
    list.append(element('p', '권한을 지정할 VM을 먼저 등록하세요.'));
    return;
  }
  for(const space of [...new Set(state.vms.map(vm=>vm.workspace||'기본'))].sort()){
    const label=element('label');const check=element('input');check.type='checkbox';check.name='space';check.value=space;
    check.checked=user.workspaces?.includes(space)||false;
    label.append(check,element('strong',space+' 작업 공간 전체'));list.append(label);
  }
  for (const vm of state.vms) {
    const checkbox = document.createElement('input');
    checkbox.type = 'checkbox';
    checkbox.name = 'vm';
    checkbox.value = vm.id;
    checkbox.checked = user.vmIds.includes(vm.id);
    const label = document.createElement('label');
    label.append(checkbox, element('span', vm.alias + ' · ' + vm.group));
    list.append(label);
  }
}

userSelect.addEventListener('change', renderGrants);
byId('grants-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const submit = form.querySelector('[type=submit]');
  submit.disabled = true;
  showMessage('users-error', '');
  showMessage('users-message', '');
  try {
    const username = userSelect.value;
    const vmIds = new FormData(form).getAll('vm');
    await api('admin/users/' + encodeURIComponent(username) + '/vms', { method: 'PUT', body: { vmIds,workspaces:new FormData(form).getAll("space") } });
    await loadUsers();
    showMessage('users-message', '접속 권한을 저장했습니다.');
  } catch (error) {
    handleError('users-error', error);
  } finally {
    submit.disabled = false;
  }
});

byId('delete-user').addEventListener('click', async event => {
  const button = event.currentTarget;
  const username = userSelect.value;
  if (!window.confirm(username + ' 계정을 삭제할까요? 접속 권한과 개인 SSH 계정도 삭제되고 열린 세션이 종료됩니다.')) return;
  button.disabled = true;
  showMessage('users-error', '');
  showMessage('users-message', '');
  try {
    await api('admin/users/' + encodeURIComponent(username), { method: 'DELETE' });
    await loadUsers();
    showMessage('users-message', username + ' 계정을 삭제했습니다.');
  } catch (error) {
    handleError('users-error', error);
  } finally {
    button.disabled = false;
  }
});

function hostsDirty() {
  return state.document && hostsText.value !== state.document.text;
}

function showHosts(doc) {
  state.document = doc;
  hostsText.value = doc.text;
  byId('hosts-save').disabled = true;
}

async function loadHosts(force = false) {
  const doc = await api('hosts/document');
  if (!force && hostsDirty()) return;
  showHosts(doc);
}

window.addEventListener('hashchange', showSection);
hostsText.addEventListener('input', () => { byId('hosts-save').disabled = !hostsDirty(); });
byId('hosts-reload').addEventListener('click', async () => {
  if (hostsDirty() && !window.confirm('저장하지 않은 변경을 지우고 최신 hosts를 불러올까요?')) return;
  try {
    await loadHosts(true);
    showMessage('hosts-message', '최신 hosts를 불러왔습니다.');
  } catch (error) {
    handleError('hosts-message', error);
  }
});
byId('hosts-form').addEventListener('submit', async event => {
  event.preventDefault();
  if (!hostsDirty()) return;
  const save = byId('hosts-save');
  save.disabled = true;
  hostsText.readOnly = true;
  try {
    showHosts(await api('hosts/document', { method: 'PUT', body: { text: hostsText.value, revision: state.document.revision } }));
    showMessage('hosts-message', '저장했습니다.');
  } catch (error) {
    handleError('hosts-message', error);
  } finally {
    hostsText.readOnly = false;
    save.disabled = !hostsDirty();
  }
});

search.addEventListener('input', render);
tagFilter.addEventListener('change', render);
byId('new-vm').addEventListener('click', () => openEditor());
byId('open-host-import').addEventListener('click', async () => {
  hostImportRequest?.abort();
  const request = new AbortController();
  hostImportRequest = request;
  resetHostImport();
  showMessage('host-import-message', 'hosts 파일을 읽는 중입니다.');
  hostImportDialog.showModal();
  try {
    const entries = await api('hosts/import', { signal: request.signal });
    if (request.signal.aborted || !hostImportDialog.open) return;
    importEntries = entries;
    const options = document.createDocumentFragment();
    for (const [index, entry] of entries.entries()) options.append(new Option(entry.name + ' · ' + entry.ip, index));
    hostCandidates.replaceChildren(options);
    hostCandidates.selectedIndex = -1;
    hostCandidates.disabled = entries.length === 0;
    showMessage('host-import-message', entries.length ? '' : '가져올 수 있는 hosts 항목이 없습니다.');
    if (entries.length) hostCandidates.focus();
  } catch (error) {
    if (!request.signal.aborted && hostImportDialog.open) {
      showMessage('host-import-message', '');
      handleError('host-import-error', error);
    }
  }
});
hostImportDialog.addEventListener('close', () => {
  if (hostImportDialog.open) return;
  hostImportRequest?.abort();
  resetHostImport();
});
hostCandidates.addEventListener('change', () => { hostImportNext.disabled = hostCandidates.selectedIndex < 0; });
byId('host-import-form').addEventListener('submit', event => {
  event.preventDefault();
  const entry = importEntries[hostCandidates.selectedIndex];
  if (!entry) return;
  hostImportDialog.close();
  openEditor(undefined, entry);
});
manageGroups.addEventListener('click', () => showGroupManagement(groupManagement.hidden));
byId('new-group').addEventListener('click', () => openGroupEditor());
for (const button of document.querySelectorAll('[data-close]')) {
  button.addEventListener('click', () => byId(button.dataset.close).close());
}

function showGroupManagement(open) {
  groupManagement.hidden = !open;
  manageGroups.setAttribute('aria-expanded', String(open));
}

function openGroupEditor(previous = '') {
  groupForm.reset();
  groupForm.dataset.previous = previous;
  groupForm.elements.name.value = previous;
  byId('group-title').textContent = previous ? '그룹 편집' : '그룹 생성';
  byId('group-save').textContent = previous ? '저장' : '생성';
  showMessage('group-error', '');
  showMessage('groups-error', '');
  groupDialog.showModal();
}

async function deleteGroup(name, button) {
  if (!window.confirm(`‘${name}’ 그룹을 삭제할까요? 소속 VM은 ‘미분류’로 이동합니다.`)) return;
  button.disabled = true;
  showMessage('groups-error', '');
  try {
    await api('groups', { method: 'DELETE', body: { name } });
    await refresh();
    manageGroups.focus();
  } catch (error) {
    handleError('groups-error', error);
  } finally {
    button.disabled = false;
  }
}

groupForm.addEventListener('submit', async event => {
  event.preventDefault();
  const previous = groupForm.dataset.previous;
  const button = byId('group-save');
  button.disabled = true;
  showMessage('group-error', '');
  try {
    const { name } = await api('groups', {
      method: previous ? 'PUT' : 'POST', body: { previous, name: groupForm.elements.name.value },
    });
    if (previous && state.group === previous) state.group = name;
    groupDialog.close();
    try { await refresh(); } catch (error) { handleError('groups-error', error); }
  } catch (error) {
    handleError('group-error', error);
  } finally {
    button.disabled = false;
  }
});

function resetHostImport() {
  importEntries = [];
  hostCandidates.replaceChildren();
  hostCandidates.disabled = true;
  hostImportNext.disabled = true;
  showMessage('host-import-message', '');
  showMessage('host-import-error', '');
}

function openEditor(vm, host) {
  if (vmMutationPending) return;
  state.editId = vm?.id || '';
  vmForm.reset();
  vmForm.elements.sshPassword.required = !vm;
  byId('password-hint').textContent = vm
    ? '기존 비밀번호를 유지하려면 비워 두세요. 주소, 계정 또는 포트를 바꾸면 다시 입력해야 합니다.'
    : '저장한 SSH 비밀번호로 이 VM에 접속합니다.';
  showMessage('vm-error', '');
  byId('delete-vm').hidden = !vm;
  byId('vm-title').textContent = vm ? 'VM 편집' : 'VM 등록';
  byId('vm-save').textContent = vm ? '저장' : '등록';
  if (vm) {
    for (const field of ['alias', 'address', 'port', 'username', 'group', 'hostsIp','owner','notes','workspace','vpnAddress']) {
      vmForm.elements[field].value = vm[field] || '';
    }
    vmForm.elements.tags.value = vm.tags.join(', ');
    vmForm.elements.skipHosts.checked = Boolean(vm.skipHosts);
  } else {
    vmForm.elements.workspace.value=byId('space-filter').value;
    vmForm.elements.group.value = state.group || ungrouped;
    if (host) {
      vmForm.elements.alias.value = host.alias;
      vmForm.elements.address.value = host.ip;
      vmForm.elements.skipHosts.checked = true;
    }
  }
  vmDialog.showModal();
}

vmDialog.addEventListener('close', () => vmForm.reset());
vmDialog.addEventListener('cancel', event => {
  if (vmMutationPending) event.preventDefault();
});

async function mutateVM(route, options) {
  if (vmMutationPending || !vmDialog.open) return;
  const focused = document.activeElement;
  const deleting = options.method === 'DELETE';
  const button = byId(deleting ? 'delete-vm' : 'vm-save');
  const label = button.textContent;
  vmMutationPending = true;
  vmForm.inert = true;
  vmForm.setAttribute('aria-busy', 'true');
  button.textContent = deleting ? '삭제 중…' : '저장 중…';
  showMessage('vm-error', '');
  try {
    await api(route, options);
  } catch (error) {
    if (vmDialog.open) handleError('vm-error', error);
    return;
  } finally {
    vmMutationPending = false;
    vmForm.inert = false;
    vmForm.removeAttribute('aria-busy');
    button.textContent = label;
    if (vmDialog.open && vmForm.contains(focused)) focused.focus();
  }
  if (!vmDialog.open) return;
  vmForm.elements.sshPassword.value = '';
  vmDialog.close();
  try {
    await refresh();
    await updateChecks();
  } catch (error) {
    handleError('page-error', error);
  }
}

vmForm.addEventListener('submit', event => {
  event.preventDefault();
  if (vmMutationPending) return;
  const id = state.editId;
  const body = Object.fromEntries(new FormData(vmForm));
  body.port = Number(body.port);
  body.skipHosts = vmForm.elements.skipHosts.checked;
  body.tags = body.tags.split(',').map(tag => tag.trim()).filter(Boolean);
  return mutateVM(id ? 'vms/' + id : 'vms', { method: id ? 'PUT' : 'POST', body });
});

byId('delete-vm').addEventListener('click', () => {
  if (vmMutationPending) return;
  const vm = state.vms.find(item => item.id === state.editId);
  if (!vm || !window.confirm(vm.alias + ' 등록을 삭제할까요?')) return;
  return mutateVM('vms/' + vm.id, { method: 'DELETE' });
});

function openTerminal(vm,network='') {
  byId('terminal-title').textContent = vm.alias + ' · SSH';
  byId('terminal-status').textContent = '연결 중…';
  byId('terminal').replaceChildren();
  terminalDialog.showModal();
  if (!window.Terminal || !window.FitAddon) {
    byId('terminal-status').textContent = '터미널 파일을 불러오지 못했습니다. 서버에서 npm ci를 실행하세요.';
    return;
  }
  const terminal = new window.Terminal({
    cursorBlink: true, scrollback: 4000, fontSize: 14, convertEol: false,
    theme: { background: '#0c1526', foreground: '#eef4ff', cursor: '#b6c8ff' },
    disableStdin: true,
  });
  const fit = new window.FitAddon.FitAddon();
  terminal.loadAddon(fit);
  terminal.open(byId('terminal'));
  const target = new URL('/api/vms/' + vm.id + '/terminal', window.location.href);
  target.searchParams.set('network',network);
  target.protocol = target.protocol === 'https:' ? 'wss:' : 'ws:';
  const socket = new WebSocket(target);
  socket.binaryType = 'arraybuffer';
  const connection = { socket, terminal, resize: null, ready: false, finished: false };
  state.terminal = connection;
  const updateSize = () => {
    fit.fit();
    if (connection.ready && socket.readyState === WebSocket.OPEN) {
      socket.send(JSON.stringify({ cols: terminal.cols, rows: terminal.rows }));
    }
  };
  const send = bytes => {
    if (!connection.ready || socket.readyState !== WebSocket.OPEN) return;
    for (let offset = 0; offset < bytes.length; offset += 32768) {
      socket.send(bytes.subarray(offset, offset + 32768));
    }
  };
  const encoder = new TextEncoder();
  terminal.onData(data => send(encoder.encode(data)));
  terminal.onBinary(data => send(Uint8Array.from(data, char => char.charCodeAt(0))));
  connection.resize = new ResizeObserver(updateSize);
  connection.resize.observe(byId('terminal'));
  terminal.focus();
  socket.addEventListener('message', event => {
    if (state.terminal !== connection) return;
    if (event.data instanceof ArrayBuffer) {
      terminal.write(new Uint8Array(event.data));
      return;
    }
    const status = JSON.parse(event.data);
    byId('terminal-status').textContent = status.message;
    connection.ready = status.state === 'ready';
    connection.finished = !connection.ready;
    terminal.options.disableStdin = !connection.ready;
    if (connection.ready) updateSize();
  });
  socket.addEventListener('close', () => {
    if (state.terminal !== connection) return;
    if (!connection.finished) {
      byId('terminal-status').textContent = connection.ready ? '연결이 끊어졌습니다.' : '서버에 연결할 수 없습니다. 로그인과 서버 상태를 확인하세요.';
    }
    connection.ready = false;
    terminal.options.disableStdin = true;
  });
}

terminalDialog.addEventListener('cancel', event => event.preventDefault());
terminalDialog.addEventListener('close', () => {
  const connection = state.terminal;
  state.terminal = null;
  if (!connection) return;
  connection.resize.disconnect();
  connection.socket.close();
  connection.terminal.dispose();
});

async function initialize() {
  const setup = await api('setup');
  if (setup.available) {
    showSetup();
  } else if (setup.required) {
    showLogin('서버를 실행한 컴퓨터에서 관리자 계정을 먼저 등록하세요.');
  } else {
    await loadWorkspace();
  }
}

initialize().catch(error => showLogin(error.status === 401 ? '' : error.message));

byId('filter-failed').onclick=e=>{const button=e.currentTarget;button.setAttribute('aria-pressed',String(button.getAttribute('aria-pressed')!=='true'));render()};
byId('space-filter').onchange=render;
async function loadActivity(){
 const events=await api('activity');
 if(byId('activity-page').hidden || byId('workspace').hidden)return;
 activityEvents=events;
 renderActivity();
}
function renderActivity(){
 const query=byId('activity-search').value.trim().toLocaleLowerCase();
 const channel=byId('activity-channel').value;
 const rows=[];
 for(const item of activityEvents){
 if(channel && item.Channel!==channel)continue;
 if(query && ![item.VM,item.User,item.Status].some(value=>value.toLocaleLowerCase().includes(query)))continue;
 const active=!item.Ended && ['접속 중','연결 중'].includes(item.Status);
 if(byId('active-only').checked && !active)continue;
 const row=element('tr');
 for(const text of [item.VM,item.User,item.Channel,new Date(item.Started).toLocaleString('ko-KR'),item.Ended?new Date(item.Ended).toLocaleTimeString('ko-KR'):'—',item.Status])row.append(element('td',text));
 const cell=element('td');
 if(active)cell.append(action('종료',async()=>{if(!confirm(item.VM+' 세션을 종료할까요?'))return;try{await api('activity/'+item.ID,{method:'DELETE'});await loadActivity()}catch(e){handleError('activity-error',e)}}));
 row.append(cell);rows.push(row);
 }
 byId('activity-rows').replaceChildren(...rows);byId('activity-empty').hidden=rows.length>0;
}
byId('active-only').onchange=renderActivity;
byId('activity-search').oninput=renderActivity;
byId('activity-channel').onchange=renderActivity;
byId('vm-sort').onchange=render;
byId('reset-filters').onclick=()=>{
 state.group=''; search.value=''; tagFilter.value=''; byId('space-filter').value='';
 byId('filter-failed').setAttribute('aria-pressed','false');render();search.focus();
};
function showDetail(vm){
 const form=byId('private-form');
 form.reset();form.dataset.vm=vm.id;byId('private-message').textContent='';
 byId('detail-title').textContent=vm.alias;
 const detail=byId('detail-values');detail.replaceChildren();
 const check=state.checks?.vms?.[vm.id];
 detail.append(element('dt','기본 연결 상태'),element('dd',checkLabels[check?.status] || checkLabels.unknown));
 if(check?.checkedAt) detail.append(element('dt','마지막 확인'),element('dd',new Date(check.checkedAt).toLocaleString('ko-KR')));
 if(checkAdvice[check?.status]) detail.append(element('dt','확인할 항목'),element('dd',checkAdvice[check.status]));
 for(const [label,value] of [['작업 공간',vm.workspace||'기본'],['그룹',vm.group],['담당자',vm.owner],['기본 접속 주소',vm.address+':'+vm.port],['VPN 주소',vm.vpnAddress],['운영 메모',vm.notes]])detail.append(element('dt',label),element('dd',value||'—'));
 const network=byId('detail-network');network.replaceChildren(new Option('기본 네트워크',''));
 if(vm.vpnAddress)network.add(new Option('VPN','vpn'));
 byId('detail-connect').onclick=()=>{byId('detail-dialog').close();openTerminal(vm,network.value)};
 byId('host-key-section').hidden=state.role!=='admin';
 byId('detail-dialog').showModal();
}
byId('detail-dialog').onclose=()=>byId('private-form').reset();
async function changePrivate(remove){
 const form=byId('private-form');
 try{await api('vms/'+form.dataset.vm+'/personal',remove?{method:'DELETE'}:{method:'PUT',body:Object.fromEntries(new FormData(form))});
 form.reset();byId('private-message').textContent=remove?'다음 접속부터 기본 계정을 사용합니다.':'다음 접속부터 내 SSH 계정을 사용합니다.';
 }catch(e){handleError('private-message',e)}
}
byId('private-form').onsubmit=e=>{e.preventDefault();changePrivate(false)};
byId('private-remove').onclick=()=>changePrivate(true);
byId('reset-host-key').onclick=async()=>{
 const vm=state.vms.find(item=>item.id===byId('private-form').dataset.vm);
 if(!vm || !confirm(vm.alias+'의 저장된 SSH 서버 키를 초기화할까요? 키가 바뀐 이유를 확인한 경우에만 진행하세요.'))return;
 try{await api('vms/'+vm.id+'/host-key',{method:'DELETE'});byId('private-message').textContent='서버 키를 초기화했습니다. 다음 연결에서 새 키를 기억합니다.';await updateChecks();
 }catch(e){handleError('private-message',e)}
};
