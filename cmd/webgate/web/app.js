const checkLabels = {unknown:'미확인',pending:'확인 중',ok:'접속 가능',error:'접속 실패',auth_failed:'인증 실패',key_changed:'서버 키 변경',timeout:'시간 초과',refused:'연결 거부',dns_failed:'DNS 실패',jump_failed:'점프 호스트 실패',jump_route:'점프 후 연결 실패'};
const checkAdvice = {
  dns_failed:'웹 서버에서 등록한 DNS 이름을 해석할 수 있는지 확인하세요.',
  timeout:'Infra Console에서 이 서버로 가는 네트워크 경로와 방화벽을 확인하세요.',
  refused:'서버의 SSH 서비스가 실행 중인지, 등록한 포트에서 수신 중인지 확인하세요.',
  auth_failed:'등록된 기본 SSH 계정과 비밀번호 또는 키를 확인하세요.',
  key_changed:'서버 담당자에게 SSH 호스트 키가 바뀌었는지 확인하세요. 정상적인 변경이면 관리자가 상세 화면에서 서버 키를 초기화할 수 있습니다.',
  jump_failed:'점프 호스트 자체에 접속할 수 있는지 먼저 확인하세요.',
  jump_route:'점프 호스트에서 이 서버의 주소와 포트에 닿는지, 점프 호스트가 TCP 포워딩을 허용하는지 확인하세요.',
  error:'등록 주소와 SSH 서비스 상태를 확인하세요.'
};
let activityEvents = [];
let auditEntries = [];
const byId = id => document.getElementById(id);
const state = { vms: [], groups: [], group: '', editId: '', selected: '', user: '', checks: null, document: null, role: '', users: [], projects: [], requests: [], shortcuts: [], incidents: [], channels: [], bulk: null, uses: new Map(), project: '', me: '', mustChange: false };
const envNames = { dev: '개발', stg: '스테이징', prd: '운영' };
const defaultProject = '기본';
const projectOf = vm => vm.workspace || defaultProject;
const ungrouped = '미분류';
const loginForm = byId('login-form');
const setupForm = byId('setup-form');
const signupForm = byId('signup-form');
const passwordForm = byId('password-form');
const wide = window.matchMedia('(min-width: 961px)');
const vmForm = byId('vm-form');
const vmDialog = byId('vm-dialog');
const hostImportDialog = byId('host-import-dialog');
const hostCandidates = byId('host-candidates');
const hostImportNext = byId('host-import-next');
const groupDialog = byId('group-dialog');
const groupForm = byId('group-form');
const groupManagement = byId('group-management');
const manageGroups = byId('manage-groups');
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
let accessSnapshot = ''; // the last projects and requests drawn
const projectDialog = byId('project-dialog');
const projectForm = byId('project-form');
const bulkDialog = byId('bulk-dialog');
const bulkForm = byId('bulk-form');
const alertDialog = byId('alert-dialog');
const alertForm = byId('alert-form');
const shortcutDialog = byId('shortcut-dialog');
const shortcutForm = byId('shortcut-form');

const themes = { '': '테마: 자동', light: '테마: 밝게', dark: '테마: 어둡게' };
function setTheme(name) {
  if (name) document.documentElement.dataset.theme = name;
  else delete document.documentElement.dataset.theme;
  byId('theme').textContent = themes[name];
}
let savedTheme = '';
try { savedTheme = localStorage.getItem('theme') || ''; } catch { /* Storage can be blocked. */ }
setTheme(Object.hasOwn(themes, savedTheme) ? savedTheme : '');
byId('theme').addEventListener('click', () => {
  const names = Object.keys(themes);
  const next = names[(names.indexOf(document.documentElement.dataset.theme || '') + 1) % names.length];
  setTheme(next);
  try { localStorage.setItem('theme', next); } catch { /* The choice lasts until reload. */ }
});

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
  byId('filter-favorite').setAttribute('aria-pressed','false');
  selectVM('');
  byId('approval').hidden = true;
  byId('devices').replaceChildren();
  showMessage('login-reason', location.hash.startsWith('#cli=') ? 'CLI 로그인을 승인하려면 먼저 로그인하세요.' : '');
  if (vmDialog.open) vmDialog.close();
  if (hostImportDialog.open) hostImportDialog.close();
  if (groupDialog.open) groupDialog.close();
  for (const item of [...terminals]) closeTerminal(item);
  auditEntries = [];
  byId('audit-rows').replaceChildren();
  const username = loginForm.elements.username.value;
  loginForm.reset();
  loginForm.elements.username.value = username;
  passwordForm.reset();
  state.role = '';
  state.users = [];
  state.groups = [];
  state.projects = [];
  state.requests = [];
  state.shortcuts = [];
  state.incidents = [];
  state.channels = [];
  setBulk(null);
  showMessage('bulk-message', '');
  state.uses = new Map();
  state.project = '';
  accessSnapshot = '';
  if (projectDialog.open) projectDialog.close();
  for (const dialog of [shortcutDialog, bulkDialog, alertDialog]) if (dialog.open) dialog.close();
  byId('join-form').reset();
  byId('member-form').reset();
  hideTemporaryPassword();
  for (const id of ['home-incidents', 'alert-channels', 'incident-rows', 'home-favorites', 'home-recent', 'home-shortcuts', 'project-shortcuts', 'home-projects', 'home-pending-list', 'project-list', 'member-rows', 'known-users', 'pending-list', 'my-requests', 'decided-list', 'user-projects']) byId(id).replaceChildren();
  showGroupManagement(false);
  state.user = '';
  byId('user-list').replaceChildren();
  byId('user-name').textContent = '';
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
  const session = await api('session');
  state.role = session.role;
  state.me = session.user;
  state.mustChange = session.mustChange;
  byId('account-name').textContent = session.user || '관리자';
  byId('main-nav').hidden = session.mustChange;
  byId('must-change').hidden = !session.mustChange;
  byId('login').hidden = true;
  byId('workspace').hidden = false;
  if (session.mustChange) {
    showSection();
    return;
  }
  await Promise.all([refresh(), loadAccess()]);
  showSection();
  await updateChecks();
  if (!state.role) return;
  clearInterval(hostsTimer);
  hostsTimer = setInterval(() => {
    loadAccess().catch(error => { if (error.status === 401) showLogin(error.message); });
    if (!byId('home-page').hidden || !byId('incidents-page').hidden) loadIncidents().catch(() => {});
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
    showMessage('login-message', '가입했습니다. 로그인한 뒤 프로젝트에 참가를 신청하세요.');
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
    if (state.mustChange) {
      location.hash = '#home';
      await loadWorkspace();
      return;
    }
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
  const [vms, groups, uses] = await Promise.all([api('vms'), state.role === 'admin' ? api('groups') : [], api('account/servers')]);
  if (!state.role) return;
  [state.vms, state.groups] = [vms, groups];
  setUses(uses);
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

function setUses(uses) {
  state.uses = new Map(uses.map(use => [use.id, use]));
}

async function loadUses() {
  const uses = await api('account/servers');
  if (!state.role) return;
  setUses(uses);
  render();
}

const isFavorite = vm => Boolean(state.uses.get(vm.id)?.favorite);

async function toggleFavorite(vm) {
  const favorite = !isFavorite(vm);
  const mark = value => { state.uses.set(vm.id, { ...state.uses.get(vm.id), id: vm.id, favorite: value }); render(); };
  mark(favorite);
  try {
    await api('vms/' + vm.id + '/favorite', { method: favorite ? 'PUT' : 'DELETE' });
  } catch (error) {
    mark(!favorite);
    handleError(byId('home-page').hidden ? 'page-error' : 'home-error', error);
  }
}

function favoriteButton(vm, place) {
  const favorite = isFavorite(vm);
  const button = action(favorite ? '★' : '☆', () => toggleFavorite(vm));
  button.className = 'star';
  button.dataset.focus = place + 'star:' + vm.id;
  button.setAttribute('aria-label', vm.alias + ' 즐겨찾기');
  button.setAttribute('aria-pressed', String(favorite));
  return button;
}

const envBadge = vm => envNames[vm.env] ? [element('span', envNames[vm.env], 'env ' + vm.env)] : [];

function agoText(time) {
  const minutes = Math.floor((Date.now() - new Date(time)) / 60000);
  if (minutes < 1) return '방금 전';
  if (minutes < 60) return minutes + '분 전';
  if (minutes < 1440) return Math.floor(minutes / 60) + '시간 전';
  if (minutes < 10080) return Math.floor(minutes / 1440) + '일 전';
  return new Date(time).toLocaleDateString('ko-KR');
}

function renderHomeServers() {
  const connected = vm => state.uses.get(vm.id)?.connected;
  const row = (vm, note, place) => {
    const check = checkState(vm);
    const item = element('li');
    const text = element('div');
    const name = element('strong', '', 'named');
    const dot = element('span', '', 'dot ' + check.kind);
    dot.setAttribute('role', 'img');
    dot.setAttribute('aria-label', check.label);
    dot.title = check.label;
    name.append(dot, element('span', vm.alias), ...envBadge(vm));
    text.append(name, element('span', note, 'hint'));
    const open = action('접속', () => openTerminal(vm));
    open.dataset.focus = place + 'open:' + vm.id;
    open.setAttribute('aria-label', vm.alias + ' 터미널 열기');
    const buttons = element('div', '', 'row-actions');
    buttons.append(favoriteButton(vm, place), open);
    item.append(text, buttons);
    return item;
  };
  const favorites = state.vms.filter(isFavorite).sort((a, b) => a.alias.localeCompare(b.alias, 'ko', { numeric: true }));
  const recent = state.vms.filter(connected).sort((a, b) => new Date(connected(b)) - new Date(connected(a))).slice(0, 5);
  byId('home-favorites').replaceChildren(...favorites.map(vm => row(vm, projectOf(vm), 'favorite-')));
  byId('home-recent').replaceChildren(...recent.map(vm => row(vm, agoText(connected(vm)), 'recent-')));
  byId('home-favorites-empty').hidden = favorites.length > 0;
  byId('home-recent-empty').hidden = recent.length > 0;
  byId('home-favorites-section').hidden = byId('home-recent-section').hidden = !state.vms.length;
}

function render() {
  const spaces = byId('space-filter');
  const chosen = spaces.value;
  const names = [...new Set(state.vms.map(projectOf))].sort();
  spaces.replaceChildren(new Option('모든 프로젝트', ''), ...names.map(name => new Option(name)));
  spaces.value = names.includes(chosen) ? chosen : '';
  const scoped = state.vms.filter(vm => !spaces.value || projectOf(vm) === spaces.value);
  const counts = new Map((spaces.value ? [] : state.groups).map(group => [group, 0]));
  const tags = new Set();
  for (const vm of scoped) {
    counts.set(vm.group, (counts.get(vm.group) || 0) + 1);
    for (const tag of vm.tags) tags.add(tag);
  }
  if (!counts.has(state.group)) state.group = '';
  const groups = byId('groups');
  const focused = document.activeElement?.dataset?.focus || '';
  const sortedGroups = Array.from(counts.keys()).sort((a, b) => a.localeCompare(b, 'ko'));
  groups.replaceChildren(...['', ...sortedGroups].map(group => {
    const button = action('', () => { state.group = group; render(); });
    button.append((group || '전체') + ' ', element('span', group ? counts.get(group) : scoped.length));
    button.setAttribute('aria-pressed', String(group === state.group));
    button.dataset.focus = 'group:' + group;
    return button;
  }));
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

  const envFilter = byId('env-filter');
  const chosenEnv = envFilter.value;
  const environments = Object.keys(envNames).filter(env => scoped.some(vm => vm.env === env));
  envFilter.replaceChildren(new Option('모든 환경', ''), ...environments.map(env => new Option(envNames[env], env)));
  envFilter.value = environments.includes(chosenEnv) ? chosenEnv : '';
  byId('env-field').hidden = !environments.length;
  const favoriteFilter = byId('filter-favorite');
  const favoritesOnly = favoriteFilter.getAttribute('aria-pressed') === 'true';
  favoriteFilter.hidden = !favoritesOnly && !scoped.some(isFavorite);

  const query = search.value.trim().toLocaleLowerCase();
  const visible = scoped.filter(vm => (!state.group || vm.group === state.group)
    && (byId('filter-failed').getAttribute('aria-pressed')!=='true' || Object.hasOwn(checkAdvice,state.checks?.vms?.[vm.id]?.status))
    && (!tagFilter.value || vm.tags.includes(tagFilter.value))
    && (!envFilter.value || vm.env === envFilter.value)
    && (!favoritesOnly || isFavorite(vm))
    && [vm.alias, vm.address, vm.username, envNames[vm.env] || '', vm.group, vm.owner || '', projectOf(vm), ...vm.tags].some(value => value.toLocaleLowerCase().includes(query)));
  const order = byId('vm-sort').value;
  if (order !== 'group') {
    const priority = vm => Number(Object.hasOwn(checkAdvice,state.checks?.vms?.[vm.id]?.status));
    visible.sort((a,b) => (order === 'failure' ? priority(b)-priority(a) : 0) || a.alias.localeCompare(b.alias,'ko',{numeric:true}));
  }
  byId('reset-filters').hidden = !(query || state.group || spaces.value || tagFilter.value || envFilter.value || favoritesOnly || byId('filter-failed').getAttribute('aria-pressed')==='true');
  state.visible = visible;
  renderBulk();
  if (!visible.some(vm => vm.id === state.selected)) selectVM(visible[0]?.id || '');
  const sections = new Map();
  for (const vm of visible) {
    const title = order === 'group' ? vm.group : '';
    sections.set(title, [...(sections.get(title) || []), vm]);
  }
  byId('vms').replaceChildren(...[...sections].map(([title, members]) => {
    const section = element('section', '', 'vm-group');
    if (title) section.append(element('h2', title));
    const list = element('ul', '');
    list.append(...members.map(vmItem));
    section.append(list);
    return section;
  }));
  renderHomeServers();
  if (focused && document.activeElement === document.body) {
    document.querySelector('[data-focus="' + CSS.escape(focused) + '"]')?.focus({ preventScroll: true });
  }
  const noVMs = state.role === 'admin' ? '등록된 서버가 없습니다.' : '접속할 수 있는 서버가 없습니다. 프로젝트 메뉴에서 참가를 신청하세요.';
  const groupEmpty = state.group && counts.get(state.group) === 0;
  showMessage('empty', visible.length ? '' : groupEmpty ? '이 그룹에 등록된 서버가 없습니다.' : state.vms.length ? '검색 조건에 맞는 서버가 없습니다.' : noVMs);
  const statuses = scoped.map(vm => state.checks?.vms?.[vm.id]).filter(Boolean);
  const complete = statuses.filter(check => check.status !== 'pending');
  const passed = complete.filter(check => check.status === 'ok').length;
  const failed = complete.length - passed;
  const run = state.checks?.running;
  const total = scoped.length;
  byId('summary').textContent = !total ? '접속할 서버가 없습니다'
    : run && !complete.length ? '서버 ' + total + '대의 연결을 확인하고 있습니다'
    : !complete.length ? '서버 ' + total + '대'
    : failed || complete.length < total ? '서버 ' + total + '대 중 ' + passed + '대에 접속할 수 있습니다'
    : '서버 ' + total + '대에 모두 접속할 수 있습니다';
  const checked = complete.map(check => check.checkedAt).filter(Boolean).sort().at(-1);
  byId('check-time').textContent = run ? '연결 확인 중입니다. ' + complete.length + '/' + statuses.length
    : checked ? '마지막 확인 ' + new Date(checked).toLocaleString('ko-KR') : total ? '아직 연결을 확인하지 않았습니다.' : '';
  const failedFilter = byId('filter-failed');
  failedFilter.textContent = '확인 필요 ' + failed + '대';
  failedFilter.hidden = !failed && failedFilter.getAttribute('aria-pressed') !== 'true';
  byId('check-vms').disabled = !state.vms.length || checkPending === 'POST' || Boolean(run);
  renderDetail();
}

function checkState(vm) {
  const status = state.checks?.vms?.[vm.id]?.status || 'unknown';
  return { label: checkLabels[status] || checkLabels.unknown, kind: Object.hasOwn(checkAdvice, status) ? 'failed' : status, advice: checkAdvice[status] || '' };
}

function sshAddress(vm) {
  return vm.username + '@' + (vm.address.includes(':') ? '[' + vm.address + ']' : vm.address) + (vm.port === 22 ? '' : ':' + vm.port);
}

function vmItem(vm) {
  const item = element('li', '', 'vm-item' + (vm.id === state.selected ? ' selected' : '') + (state.bulk ? ' choosing' : ''));
  item.dataset.vm = vm.id;
  const check = checkState(vm);
  const pick = action('', () => { selectVM(vm.id); openSheet(); });
  pick.className = 'vm-pick';
  pick.dataset.focus = 'vm:' + vm.id;
  pick.setAttribute('aria-pressed', String(vm.id === state.selected));
  const name = element('span', '', 'vm-name named');
  name.append(element('span', vm.alias), ...envBadge(vm));
  pick.append(element('span', '', 'dot ' + check.kind), name, element('span', sshAddress(vm), 'vm-address'),
    element('span', vm.tags.join(', '), 'vm-tags'), element('span', check.label, 'vm-state ' + check.kind));
  pick.addEventListener('dblclick', () => { if (wide.matches) openTerminal(vm); });
  const open = action('접속', () => openTerminal(vm));
  open.className = 'vm-open';
  open.dataset.focus = 'open:' + vm.id;
  open.setAttribute('aria-label', vm.alias + ' 터미널 열기');
  if (!state.bulk) {
    item.append(pick, favoriteButton(vm, 'list-'), open);
    return item;
  }
  const box = element('input');
  box.type = 'checkbox';
  box.checked = state.bulk.has(vm.id);
  box.disabled = !managesVM(vm);
  box.dataset.focus = 'bulk:' + vm.id;
  box.setAttribute('aria-label', vm.alias + ' 선택');
  box.addEventListener('change', () => {
    if (box.checked) state.bulk.add(vm.id);
    else state.bulk.delete(vm.id);
    renderBulk();
  });
  item.append(box, pick);
  return item;
}

// Choosing lasts across searches, so VMs from different filters can be edited together.
function setBulk(chosen) {
  if (state.bulk === chosen) return;
  state.bulk = chosen;
  byId('bulk-start').setAttribute('aria-pressed', String(Boolean(chosen)));
  if (state.role) render();
}

function renderBulk() {
  byId('bulk-bar').hidden = !state.bulk;
  if (!state.bulk) return;
  const managed = new Set(state.vms.filter(managesVM).map(vm => vm.id));
  for (const id of state.bulk) if (!managed.has(id)) state.bulk.delete(id);
  const shown = state.visible.filter(vm => managed.has(vm.id));
  const chosen = shown.filter(vm => state.bulk.has(vm.id)).length;
  const all = byId('bulk-all');
  all.checked = shown.length > 0 && chosen === shown.length;
  all.indeterminate = chosen > 0 && chosen < shown.length;
  all.disabled = !shown.length;
  byId('bulk-count').textContent = state.bulk.size + '대 선택' + (state.bulk.size > chosen ? ' (목록에 없는 ' + (state.bulk.size - chosen) + '대 포함)' : '');
  byId('bulk-edit').disabled = !state.bulk.size;
}

byId('bulk-start').addEventListener('click', () => { showMessage('bulk-message', ''); setBulk(state.bulk ? null : new Set()); });
byId('bulk-cancel').addEventListener('click', () => { setBulk(null); byId('bulk-start').focus(); });
byId('bulk-all').addEventListener('change', event => {
  for (const vm of state.visible.filter(managesVM)) {
    if (event.target.checked) state.bulk.add(vm.id);
    else state.bulk.delete(vm.id);
  }
  render();
});
byId('bulk-edit').addEventListener('click', () => {
  const vms = state.vms.filter(vm => state.bulk.has(vm.id));
  bulkForm.reset();
  const keep = () => new Option('바꾸지 않음', 'keep');
  const groups = [...new Set([ungrouped, ...state.groups, ...state.vms.map(vm => vm.group)])];
  bulkForm.elements.group.replaceChildren(keep(), ...groups.map(name => new Option(name, 'to:' + name)));
  bulkForm.elements.workspace.replaceChildren(keep(), ...managedProjects().sort((a, b) => a.localeCompare(b, 'ko')).map(name => new Option(name, 'to:' + name)));
  byId('bulk-tags').replaceChildren(...[...new Set(vms.flatMap(vm => vm.tags))].sort().map(tag => new Option(tag)));
  byId('bulk-title').textContent = '서버 ' + vms.length + '대 편집';
  byId('bulk-names').textContent = vms.slice(0, 8).map(vm => vm.alias).join(', ') + (vms.length > 8 ? ' 외 ' + (vms.length - 8) + '대' : '');
  showMessage('bulk-error', '');
  bulkDialog.showModal();
});
const splitTags = value => value.split(',').map(tag => tag.trim()).filter(Boolean);
bulkForm.addEventListener('submit', async event => {
  event.preventDefault();
  const { env, group, workspace, owner, addTags, removeTags } = bulkForm.elements;
  const body = { ids: [...state.bulk] };
  if (env.value !== 'keep') body.env = env.value;
  if (group.value !== 'keep') body.group = group.value.slice(3);
  if (workspace.value !== 'keep') body.workspace = workspace.value.slice(3);
  if (owner.value.trim()) body.owner = owner.value.trim();
  if (splitTags(addTags.value).length) body.addTags = splitTags(addTags.value);
  if (splitTags(removeTags.value).length) body.removeTags = splitTags(removeTags.value);
  if (Object.keys(body).length === 1) {
    showMessage('bulk-error', '바꿀 항목을 하나 이상 선택하세요.');
    return;
  }
  byId('bulk-save').disabled = true;
  try {
    await api('vms', { method: 'PUT', body });
    bulkDialog.close();
    setBulk(null);
    showMessage('bulk-message', '서버 ' + body.ids.length + '대를 저장했습니다.');
    await Promise.all([refresh(), loadAccess()]);
  } catch (error) {
    handleError(bulkDialog.open ? 'bulk-error' : 'page-error', error);
  } finally {
    byId('bulk-save').disabled = false;
  }
});

function spanText(from, to) {
  const minutes = Math.max(1, Math.round((new Date(to) - new Date(from)) / 60000));
  if (minutes < 60) return minutes + '분';
  if (minutes < 1440) return Math.floor(minutes / 60) + '시간 ' + minutes % 60 + '분';
  return Math.floor(minutes / 1440) + '일 ' + Math.floor(minutes / 60) % 24 + '시간';
}

async function loadIncidents() {
  const incidents = await api('incidents');
  if (!state.role) return;
  state.incidents = incidents;
  renderIncidents();
}

function renderIncidents() {
  const current = item => state.vms.find(vm => vm.id === item.vmId);
  const open = state.incidents.filter(item => !item.ended && current(item));
  byId('home-incidents').replaceChildren(...open.map(item => {
    const vm = current(item);
    const row = listRow('', (checkLabels[item.status] || checkLabels.error) + ', ' + spanText(item.started, new Date()) + '째 접속할 수 없습니다.',
      action('자세히', () => { showServers('', vm.alias); selectVM(vm.id); }));
    const name = row.querySelector('strong');
    name.className = 'named';
    name.append(element('span', vm.alias), ...envBadge(vm));
    return row;
  }));
  byId('home-incidents-section').hidden = !open.length;
  const time = value => new Date(value).toLocaleString('ko-KR');
  byId('incident-rows').replaceChildren(...state.incidents.map(item => {
    const row = element('tr');
    row.append(element('td', current(item)?.alias || item.vm), element('td', checkLabels[item.status] || checkLabels.error), element('td', time(item.started)),
      element('td', item.ended ? time(item.ended) : '진행 중', item.ended ? '' : 'ongoing'), element('td', spanText(item.started, item.ended || new Date())));
    return row;
  }));
  byId('incidents-empty').hidden = state.incidents.length > 0;
}

async function loadChannels() {
  const channels = await api('alerts');
  if (state.role !== 'admin') return;
  state.channels = channels;
  byId('alert-channels').replaceChildren(...channels.map(item => {
    const status = item.lastError ? '최근 전송 실패: ' + item.lastError : item.lastSent ? '마지막 전송 ' + new Date(item.lastSent).toLocaleString('ko-KR') : '아직 보낸 알림이 없습니다.';
    const test = action('시험 전송', event => testChannel(item, event.currentTarget));
    const edit = action('편집', () => openAlertForm(item));
    test.setAttribute('aria-label', item.name + ' 시험 전송');
    edit.setAttribute('aria-label', item.name + ' 편집');
    const row = listRow(item.name, [item.project || '모든 서버', item.host].filter(Boolean).join(', '), test, edit);
    row.firstChild.append(element('span', status, item.lastError ? 'error block small' : 'hint block'));
    return row;
  }));
  byId('alert-channels-empty').hidden = channels.length > 0;
}

async function testChannel(item, button) {
  button.disabled = true;
  showMessage('incident-error', '');
  showMessage('incident-message', '');
  try {
    await api('alerts/' + item.id + '/test', { method: 'POST' });
    showMessage('incident-message', item.name + '에 시험 알림을 보냈습니다.');
  } catch (error) {
    handleError('incident-error', error);
  } finally {
    button.disabled = false;
  }
  if (state.role) await loadChannels().catch(error => handleError('incident-error', error));
}

function openAlertForm(item) {
  alertForm.reset();
  alertForm.dataset.id = item?.id || '';
  const { name, project, url } = alertForm.elements;
  project.replaceChildren(new Option('모든 서버', ''), ...managedProjects().sort((a, b) => a.localeCompare(b, 'ko')).map(value => new Option(value + ' 프로젝트', value)));
  name.value = item?.name || '';
  project.value = item?.project || '';
  url.required = !item;
  byId('alert-url-hint').textContent = item ? '저장된 주소를 그대로 쓰려면 비워 두세요.' : '메신저에서 만든 수신 웹훅 주소입니다. 암호화해 저장하고 다시 표시하지 않습니다.';
  byId('alert-title').textContent = item ? '알림 채널 편집' : '알림 채널 추가';
  byId('alert-save').textContent = item ? '저장' : '추가';
  byId('alert-delete').hidden = !item;
  showMessage('alert-error', '');
  alertDialog.showModal();
}

async function changeChannel(method, body) {
  const id = alertForm.dataset.id;
  const buttons = [byId('alert-save'), byId('alert-delete')];
  for (const button of buttons) button.disabled = true;
  try {
    await api('alerts' + (id ? '/' + id : ''), { method, body });
    alertDialog.close();
    await loadChannels();
  } catch (error) {
    handleError(alertDialog.open ? 'alert-error' : 'incident-error', error);
  } finally {
    for (const button of buttons) button.disabled = false;
  }
}
alertForm.addEventListener('submit', event => {
  event.preventDefault();
  changeChannel(alertForm.dataset.id ? 'PUT' : 'POST', Object.fromEntries(new FormData(alertForm)));
});
byId('alert-delete').addEventListener('click', () => {
  if (window.confirm(alertForm.elements.name.value + ' 알림 채널을 삭제할까요?')) changeChannel('DELETE');
});
byId('new-alert').addEventListener('click', () => openAlertForm());

// selectVM leaves the personal account form alone while the same VM stays selected, so a refresh never clears typing.
function selectVM(id) {
  if (id === state.selected && id) return;
  state.selected = id;
  const form = byId('private-form');
  form.reset();
  form.dataset.vm = id;
  form.dataset.auth = 'new';
  updateAuth(form);
  byId('private-message').textContent = '';
  byId('private-section').open = false;
  byId('host-key-section').open = false;
  byId('detail-network').value = '';
  if (!id) closeSheet();
  for (const item of document.querySelectorAll('.vm-item')) {
    const selected = item.dataset.vm === id;
    item.classList.toggle('selected', selected);
    item.querySelector('.vm-pick').setAttribute('aria-pressed', String(selected));
  }
  renderDetail();
}

function openSheet() {
  if (wide.matches) return;
  byId('detail').classList.add('open');
  byId('detail').focus();
}

function closeSheet() {
  const sheet = byId('detail');
  if (!sheet.classList.contains('open')) return;
  sheet.classList.remove('open');
  document.querySelector('.vm-item.selected .vm-pick')?.focus();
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

const pages = { home: 'home-page', vms: 'vm-page', activity: 'activity-page', audit: 'audit-page', incidents: 'incidents-page', projects: 'projects-page', access: 'access-page', users: 'users-page', hosts: 'hosts-page', cli: 'cli-page', settings: 'settings-page' };

function showSection() {
  if (byId('workspace').hidden) return;
  const admin = state.role === 'admin';
  const [name, code] = location.hash.slice(1).split('=');
  const wanted = state.mustChange ? 'settings' : name === 'groups' ? 'vms' : name;
  const page = Object.hasOwn(pages, wanted) && (admin || ['home', 'vms', 'projects', 'access', 'cli', 'settings'].includes(wanted)) ? wanted : 'home';
  if (page !== 'settings' && !byId('settings-page').hidden) passwordForm.reset();
  if (page !== 'vms') closeSheet();
  if (byId(pages[page]).hidden) window.scrollTo(0, 0);
  for (const [key, id] of Object.entries(pages)) byId(id).hidden = key !== page;
  for (const link of document.querySelectorAll('[data-page]')) {
    link.hidden = 'admin' in link.dataset && !admin;
    if (link.dataset.page === (['audit', 'incidents'].includes(page) ? 'activity' : page)) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  manageGroups.hidden = byId('open-host-import').hidden = !admin;
  byId('new-vm').hidden = byId('bulk-start').hidden = !managedProjects().length;
  if (page !== 'vms') { setBulk(null); showMessage('bulk-message', ''); }
  if (page !== 'vms' || !admin) showGroupManagement(false);
  else if (name === 'groups') showGroupManagement(true);
  if (page === 'activity') loadActivity().catch(error => handleError('activity-error', error));
  if (page === 'audit') loadAudit().catch(error => handleError('audit-error', error));
  if (page !== 'incidents') showMessage('incident-message', '');
  if (page === 'incidents') Promise.all([loadIncidents(), loadChannels()]).catch(error => handleError('incident-error', error));
  if (page === 'home') Promise.all([loadAccess(), loadUses(), loadIncidents()]).catch(error => handleError('home-error', error));
  if (page === 'projects') openProjects().catch(error => handleError('project-error', error));
  if (page === 'access') loadAccess().catch(error => handleError('access-error', error));
  if (page !== 'users') hideTemporaryPassword();
  if (page === 'users') loadUsers().catch(error => handleError('users-error', error));
  if (page === 'hosts' && !hostsDirty()) loadHosts().catch(error => handleError('hosts-message', error));
  if (page === 'cli') showCLI(code);
}

async function showCLI(code) {
  showMessage('cli-error', '');
  showMessage('cli-message', '');
  byId('approval').hidden = true;
  if (code) await showApproval(decodeURIComponent(code));
  loadDevices().catch(error => handleError('cli-error', error));
  const installer = await fetch('/cli/install.sh', { method: 'HEAD' }).catch(() => null);
  const available = Boolean(installer?.ok);
  byId('install-windows').hidden = !available;
  byId('install-text').textContent = available
    ? 'macOS와 Linux 터미널에서 실행하세요. 설치가 끝나면 브라우저가 열리고, 승인을 누르면 로그인됩니다.'
    : '이 서버는 CLI 파일을 배포하지 않습니다. 소스 폴더에서 빌드한 뒤 로그인하세요.';
  byId('install-command').textContent = available
    ? 'curl -fsSL ' + location.origin + '/cli/install.sh | sh -s -- ' + location.origin
    : 'go build -o infra-admin . && ./infra-admin login ' + location.origin;
}

async function showApproval(code) {
  try {
    const request = await api('account/cli-requests/' + encodeURIComponent(code));
    byId('approval-title').textContent = request.device + '에서 CLI 로그인을 요청했습니다';
    byId('approval-code').textContent = request.code;
    byId('approval').hidden = false;
    byId('approve').focus();
  } catch (error) {
    history.replaceState(null, '', '#cli');
    handleError('cli-error', error);
  }
}

async function answerApproval(allow) {
  const buttons = [byId('approve'), byId('deny')];
  for (const button of buttons) button.disabled = true;
  showMessage('cli-error', '');
  try {
    await api('account/cli-requests/' + encodeURIComponent(byId('approval-code').textContent), { method: 'POST', body: { allow } });
    byId('approval').hidden = true;
    history.replaceState(null, '', '#cli');
    showMessage('cli-message', allow ? '승인했습니다. 터미널로 돌아가세요.' : '거절했습니다.');
    if (allow) setTimeout(() => loadDevices().catch(() => {}), 2500); // The CLI collects its login within two seconds.
  } catch (error) {
    handleError('cli-error', error);
  } finally {
    for (const button of buttons) button.disabled = false;
  }
}
byId('approve').addEventListener('click', () => answerApproval(true));
byId('deny').addEventListener('click', () => answerApproval(false));
byId('code-form').addEventListener('submit', event => {
  event.preventDefault();
  const raw = byId('code-input').value.toUpperCase().replace('-', '');
  event.target.reset();
  showMessage('cli-message', '');
  showMessage('cli-error', '');
  showApproval(raw.slice(0, 4) + '-' + raw.slice(4));
});

async function loadDevices() {
  const devices = await api('account/devices');
  if (byId('workspace').hidden) return;
  byId('devices').replaceChildren(...devices.map(device => {
    const item = element('li');
    const text = element('div');
    text.append(element('strong', device.device || 'CLI'), element('span', new Date(device.expires).toLocaleDateString('ko-KR') + '까지 로그인 유지', 'hint'));
    const remove = action('연결 해제', async () => {
      if (!window.confirm((device.device || 'CLI') + ' 연결을 해제할까요? 이 기기에서는 다시 로그인해야 합니다. 이미 열린 SSH 접속은 끊기지 않을 수 있습니다.')) return;
      try {
        await api('account/devices/' + device.id, { method: 'DELETE' });
        await loadDevices();
      } catch (error) {
        handleError('cli-error', error);
      }
    });
    remove.className = 'danger';
    remove.setAttribute('aria-label', (device.device || 'CLI') + ' 연결 해제');
    item.append(text, remove);
    return item;
  }));
  byId('devices-empty').hidden = devices.length > 0;
}

for (const button of document.querySelectorAll('[data-copy]')) {
  button.addEventListener('click', async () => {
    const source = byId(button.dataset.copy);
    try {
      await navigator.clipboard.writeText(source.textContent);
      button.textContent = '복사됨';
    } catch { // Plain HTTP pages have no clipboard access.
      window.getSelection().selectAllChildren(source);
      button.textContent = '선택됨';
    }
    setTimeout(() => { button.textContent = '복사'; }, 1500);
  });
}

async function loadUsers() {
  const users = await api('admin/users');
  if (state.role !== 'admin') return;
  state.users = users;
  if (!users.some(user => user.username === state.user)) state.user = users[0]?.username || '';
  byId('users-empty').hidden = users.length !== 0;
  byId('users-split').hidden = users.length === 0;
  renderUsers();
}

function renderUsers() {
  byId('user-list').replaceChildren(...state.users.map(user => {
    const button = action('', () => {
      state.user = user.username;
      hideTemporaryPassword();
      showMessage('users-message', '');
      renderUsers();
      byId('user-list').querySelector('[aria-pressed="true"]')?.focus();
    });
    button.append(user.name, element('span', [user.username, user.disabled ? '사용 중지' : user.admin ? '시스템 관리자' : ''].filter(Boolean).join(', ')));
    button.setAttribute('aria-pressed', String(user.username === state.user));
    return button;
  }));
  renderGrants();
}

function renderGrants() {
  const user = state.users.find(item => item.username === state.user);
  const list = byId('vm-grants');
  list.replaceChildren();
  byId('grant-search').value = '';
  if (!user) return;
  byId('user-name').textContent = user.name;
  byId('user-details').textContent = [user.username, user.organization, user.phone].join(', ');
  const own = user.username === state.me;
  byId('user-status').textContent = [user.disabled ? '사용이 중지된 계정입니다.' : user.admin ? '시스템 관리자입니다. 모든 프로젝트에 접속할 수 있습니다.' : '',
    user.mustChange ? '임시 비밀번호를 아직 바꾸지 않았습니다.' : '',
    user.lastLogin ? '마지막 로그인 ' + new Date(user.lastLogin).toLocaleString('ko-KR') : '로그인한 적이 없습니다.'].filter(Boolean).join(' ');
  byId('user-admin').textContent = user.admin ? '시스템 관리자 해제' : '시스템 관리자로 지정';
  byId('user-disabled').textContent = user.disabled ? '계정 사용 재개' : '계정 사용 중지';
  for (const id of ['user-admin', 'user-disabled', 'user-password', 'delete-user']) byId(id).disabled = own;
  const memberships = user.memberships || [];
  byId('user-projects').replaceChildren(...memberships.map(item => listRow(item.project, roleNames[item.role] + ', ' + untilText(item.expires),
    action('프로젝트 보기', () => showProject(item.project)))));
  byId('user-projects-empty').hidden = memberships.length > 0;
  if (!state.vms.length) {
    list.append(element('p', '권한을 지정할 서버를 먼저 등록하세요.'));
    return;
  }
  const option = (name, value, checked, title, note) => {
    const checkbox = element('input');
    checkbox.type = 'checkbox';
    checkbox.name = name;
    checkbox.value = value;
    checkbox.checked = checked;
    const label = element('label');
    label.append(checkbox, element('span', title), element('span', note));
    list.append(label);
  };
  for (const vm of state.vms) option('vm', vm.id, user.vmIds.includes(vm.id), vm.alias, projectOf(vm));
}
byId('grant-search').addEventListener('input', event => {
  const query = event.target.value.trim().toLocaleLowerCase();
  for (const label of byId('vm-grants').querySelectorAll('label')) label.hidden = !label.textContent.toLocaleLowerCase().includes(query);
});
byId('grant-search').addEventListener('keydown', event => { if (event.key === 'Enter') event.preventDefault(); });
byId('grants-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const submit = form.querySelector('[type=submit]');
  submit.disabled = true;
  showMessage('users-error', '');
  showMessage('users-message', '');
  try {
    const username = state.user;
    const vmIds = new FormData(form).getAll('vm');
    await api('admin/users/' + encodeURIComponent(username) + '/vms', { method: 'PUT', body: { vmIds } });
    await loadUsers();
    showMessage('users-message', username + '의 개별 서버 권한을 저장했습니다.');
  } catch (error) {
    handleError('users-error', error);
  } finally {
    submit.disabled = false;
  }
});

byId('delete-user').addEventListener('click', async event => {
  const button = event.currentTarget;
  const username = state.user;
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

function hideTemporaryPassword() {
  byId('temporary').hidden = true;
  byId('temporary-password').textContent = '';
}

async function changeUser(button, question, change, done) {
  const user = state.users.find(item => item.username === state.user);
  if (!user || !window.confirm(user.username + question)) return;
  button.disabled = true;
  hideTemporaryPassword();
  showMessage('users-error', '');
  showMessage('users-message', '');
  try {
    const result = await change(user, 'admin/users/' + encodeURIComponent(user.username));
    await loadUsers();
    showMessage('users-message', user.username + done);
    return result;
  } catch (error) {
    handleError('users-error', error);
  } finally {
    button.disabled = state.user === state.me;
  }
}
byId('user-admin').addEventListener('click', event => {
  const admin = state.users.find(item => item.username === state.user)?.admin;
  changeUser(event.currentTarget, admin ? ' 계정의 시스템 관리자 역할을 해제할까요?' : ' 계정을 시스템 관리자로 지정할까요? 모든 서버와 사용자를 관리할 수 있게 됩니다.',
    (user, route) => api(route + '/account', { method: 'PUT', body: { admin: !user.admin, disabled: user.disabled } }), ' 계정의 역할을 변경했습니다.');
});
byId('user-disabled').addEventListener('click', event => {
  const disabled = state.users.find(item => item.username === state.user)?.disabled;
  changeUser(event.currentTarget, disabled ? ' 계정을 다시 사용하게 할까요?' : ' 계정의 사용을 중지할까요? 열린 접속이 종료되고 로그인할 수 없습니다.',
    (user, route) => api(route + '/account', { method: 'PUT', body: { admin: user.admin, disabled: !user.disabled } }), ' 계정의 상태를 변경했습니다.');
});
byId('user-password').addEventListener('click', async event => {
  const result = await changeUser(event.currentTarget, ' 계정에 임시 비밀번호를 발급할까요? 지금 비밀번호는 쓸 수 없게 되고 모든 기기에서 로그아웃됩니다.',
    (user, route) => api(route + '/password', { method: 'POST' }), ' 계정의 임시 비밀번호를 발급했습니다.');
  if (!result) return;
  byId('temporary-password').textContent = result.password;
  byId('temporary').hidden = false;
});

const roleNames = { manager: '프로젝트 관리자', member: '멤버' };
const requestNames = { pending: '승인 대기', approved: '승인됨', denied: '반려됨' };

const ended = expires => Boolean(expires) && new Date(expires) <= new Date();
function untilText(expires) {
  if (!expires) return '기한 없음';
  return new Date(expires).toLocaleDateString('ko-KR') + (ended(expires) ? ' 만료됨' : '까지');
}
const daysText = days => days ? days + '일' : '기한 없음';
const managedProjects = () => state.projects.filter(project => project.manage).map(project => project.name)
  .concat(state.role === 'admin' && !state.projects.some(project => project.name === defaultProject) ? [defaultProject] : []);
const managesVM = vm => managedProjects().includes(projectOf(vm));

function listRow(title, note, ...controls) {
  const row = element('li');
  const text = element('div');
  text.append(element('strong', title), element('span', note, 'hint'));
  const buttons = element('div', '', 'row-actions');
  buttons.append(...controls);
  row.append(text, buttons);
  return row;
}

function daySelect(selected = 0) {
  const select = element('select');
  for (const days of new Set([0, 7, 30, 90, selected])) select.append(new Option(daysText(days), days));
  select.value = selected;
  return select;
}

// loadAccess redraws only after a change, so choices made in the lists survive the regular refresh.
async function loadAccess() {
  const [projects, requests, shortcuts] = await Promise.all([api('projects'), api('requests'), api('shortcuts')]);
  if (!state.role) return;
  const snapshot = JSON.stringify([projects, requests, shortcuts]);
  if (snapshot === accessSnapshot) return;
  const joined = list => JSON.stringify(list.map(project => [project.name, project.role, project.vms]));
  const vmsChanged = accessSnapshot && joined(projects) !== joined(state.projects);
  accessSnapshot = snapshot;
  state.projects = projects;
  state.requests = requests;
  state.shortcuts = shortcuts;
  renderHome();
  renderShortcuts();
  renderAccess();
  renderProjectList();
  renderProject();
  byId('new-vm').hidden = byId('bulk-start').hidden = !managedProjects().length;
  if (vmsChanged) await refresh();
  else renderDetail();
}

function showProject(name) {
  state.project = name;
  renderProjectList();
  renderProject();
  location.hash = '#projects';
}

function showServers(name, query = '') {
  byId('reset-filters').click();
  byId('space-filter').value = name;
  search.value = query;
  render();
  location.hash = '#vms';
}

function renderHome() {
  const waiting = state.requests.filter(request => request.manage && request.status === 'pending');
  const mine = state.requests.filter(request => request.mine && request.status === 'pending');
  const link = (label, hash) => action(label, () => { location.hash = hash; });
  byId('home-pending-list').replaceChildren(
    ...(waiting.length ? [listRow('참가 신청 ' + waiting.length + '건', '승인하거나 반려해야 합니다.', link('신청 보기', '#access'))] : []),
    ...mine.map(request => listRow(request.project + ' 참가 신청', '프로젝트 관리자의 승인을 기다리고 있습니다.', link('내 신청 보기', '#access'))));
  byId('home-pending').hidden = !waiting.length && !mine.length;
  const projects = state.projects.filter(project => project.role || project.manage || project.expires);
  byId('home-projects').replaceChildren(...projects.map(project => {
    const role = project.role ? roleNames[project.role] + ', ' + untilText(project.expires) : project.manage ? '' : '권한이 만료되었습니다.';
    const buttons = [action('프로젝트 보기', () => showProject(project.name))];
    if (project.vms) buttons.unshift(action('서버 보기', () => showServers(project.name)));
    return listRow(project.name, [project.manage || project.role ? '서버 ' + project.vms + '대' : '', role].filter(Boolean).join(', '), ...buttons);
  }));
  byId('home-projects-empty').hidden = projects.length > 0;
}

// The server accepts only http and https addresses.
function shortcutItem(item, showProject) {
  const row = element('li');
  const link = element('a');
  link.href = item.url;
  link.target = '_blank';
  link.rel = 'noopener noreferrer';
  const note = [showProject ? item.project || '모든 사용자' : '', item.description || new URL(item.url).host].filter(Boolean).join(', ');
  link.append(element('strong', item.name), element('span', note, 'hint'));
  row.append(link);
  if (item.manage) {
    const edit = action('편집', () => openShortcutForm(item));
    edit.className = 'quiet';
    edit.setAttribute('aria-label', item.name + ' 바로가기 편집');
    row.append(edit);
  }
  return row;
}

function renderShortcuts() {
  const manager = managedProjects().length > 0;
  byId('home-shortcuts').replaceChildren(...state.shortcuts.map(item => shortcutItem(item, true)));
  byId('home-shortcuts-section').hidden = !state.shortcuts.length && !manager;
  byId('home-shortcuts-empty').hidden = state.shortcuts.length > 0;
  byId('new-shortcut').hidden = !manager;
}

function openShortcutForm(item, project) {
  shortcutForm.reset();
  shortcutForm.dataset.id = item?.id || '';
  const { name, url, description, project: target } = shortcutForm.elements;
  target.replaceChildren(...(state.role === 'admin' ? [new Option('모든 사용자', '')] : []),
    ...managedProjects().sort((a, b) => a.localeCompare(b, 'ko')).map(value => new Option(value + ' 멤버', value)));
  target.value = item ? item.project : project ?? target.options[0].value;
  name.value = item?.name || '';
  url.value = item?.url || '';
  description.value = item?.description || '';
  byId('shortcut-title').textContent = item ? '바로가기 편집' : '바로가기 추가';
  byId('shortcut-save').textContent = item ? '저장' : '추가';
  byId('shortcut-delete').hidden = !item;
  showMessage('shortcut-error', '');
  shortcutDialog.showModal();
}
async function changeShortcut(method, body) {
  const id = shortcutForm.dataset.id;
  const buttons = [byId('shortcut-save'), byId('shortcut-delete')];
  for (const button of buttons) button.disabled = true;
  try {
    await api('shortcuts' + (id ? '/' + id : ''), { method, body });
    shortcutDialog.close();
    await loadAccess();
  } catch (error) {
    handleError(shortcutDialog.open ? 'shortcut-error' : 'home-error', error);
  } finally {
    for (const button of buttons) button.disabled = false;
  }
}
shortcutForm.addEventListener('submit', event => {
  event.preventDefault();
  changeShortcut(shortcutForm.dataset.id ? 'PUT' : 'POST', Object.fromEntries(new FormData(shortcutForm)));
});
byId('shortcut-delete').addEventListener('click', () => {
  if (window.confirm(shortcutForm.elements.name.value + ' 바로가기를 삭제할까요?')) changeShortcut('DELETE');
});
byId('new-shortcut').addEventListener('click', () => openShortcutForm());
byId('project-new-shortcut').addEventListener('click', () => openShortcutForm(undefined, state.project));

byId('home-search').addEventListener('submit', event => {
  event.preventDefault();
  const query = event.currentTarget.elements.query;
  showServers('', query.value.trim());
  query.value = '';
});

function renderAccess() {
  const managed = state.requests.filter(request => request.manage);
  const pending = managed.filter(request => request.status === 'pending');
  const mine = state.requests.filter(request => request.mine);
  const decided = managed.filter(request => request.status !== 'pending').slice(0, 20);
  const manager = managedProjects().length > 0;
  byId('access-count').textContent = pending.length;
  byId('access-count').hidden = !pending.length;
  byId('access-count').setAttribute('aria-label', '승인 대기 ' + pending.length + '건');
  byId('pending-section').hidden = byId('decided-section').hidden = !manager;
  const who = request => (request.name || request.username) + ' (' + [request.username, request.organization].filter(Boolean).join(', ') + ')';
  byId('pending-list').replaceChildren(...pending.map(request => {
    const days = daySelect(request.days);
    days.setAttribute('aria-label', who(request) + ' 권한 기간');
    const allow = action('승인', event => answerRequest(request, true, Number(days.value), event.currentTarget));
    allow.className = 'primary';
    const row = listRow(who(request) + ', ' + request.project, request.reason, days, allow, action('반려', event => answerRequest(request, false, 0, event.currentTarget)));
    return row;
  }));
  byId('my-requests').replaceChildren(...mine.map(request => listRow(request.project,
    [requestNames[request.status], daysText(request.days), new Date(request.created).toLocaleDateString('ko-KR') + ' 신청', request.reason].join(', '),
    ...(request.status === 'pending' ? [action('신청 취소', () => cancelRequest(request, 'access-error'))] : []))));
  byId('decided-list').replaceChildren(...decided.map(request => listRow(who(request) + ', ' + request.project,
    [requestNames[request.status], ...(request.status === 'approved' ? [daysText(request.days)] : []), request.decidedBy, new Date(request.decidedAt).toLocaleString('ko-KR')].join(', '))));
  byId('pending-empty').hidden = pending.length > 0;
  byId('my-requests-empty').hidden = mine.length > 0;
  byId('decided-empty').hidden = decided.length > 0;
}

async function answerRequest(request, allow, days, button) {
  if (!allow && !window.confirm(request.username + '의 ' + request.project + ' 참가 신청을 반려할까요?')) return;
  button.disabled = true;
  showMessage('access-error', '');
  showMessage('access-message', '');
  try {
    await api('requests/' + request.id, { method: 'POST', body: { allow, days } });
    showMessage('access-message', request.username + '의 ' + request.project + ' 참가를 ' + (allow ? '승인했습니다.' : '반려했습니다.'));
  } catch (error) {
    handleError('access-error', error);
  } finally {
    button.disabled = false;
  }
  await loadAccess().catch(error => handleError('access-error', error));
}

async function cancelRequest(request, errorId) {
  showMessage(errorId, '');
  try {
    await api('requests/' + request.id, { method: 'DELETE' });
    await loadAccess();
  } catch (error) {
    handleError(errorId, error);
  }
}

async function openProjects() {
  showMessage('project-error', '');
  showMessage('project-message', '');
  byId('new-project').hidden = state.role !== 'admin';
  await loadAccess();
  renderProjectList();
  renderProject();
  if (state.role !== 'admin') return;
  const users = await api('admin/users');
  byId('known-users').replaceChildren(...users.map(user => new Option(user.name, user.username)));
}

const currentProject = () => state.projects.find(project => project.name === state.project);

function renderProjectList() {
  const joined = project => project.role || project.expires || project.manage;
  if (!currentProject()) state.project = (state.projects.find(joined) || state.projects[0])?.name || '';
  byId('projects-split').hidden = !state.projects.length;
  showMessage('projects-empty', state.projects.length ? '' : state.role === 'admin' ? '프로젝트가 없습니다. 프로젝트를 만들고 서버를 등록하세요.' : '참가를 신청할 수 있는 프로젝트가 없습니다. 관리자에게 문의하세요.');
  const section = (title, projects) => {
    if (!projects.length) return [];
    return [element('h3', title), ...projects.map(project => {
      const button = action('', () => {
        state.project = project.name;
        showMessage('project-error', '');
        showMessage('project-message', '');
        byId('join-form').reset();
        byId('member-form').reset();
        renderProjectList();
        renderProject();
        byId('project-list').querySelector('[aria-pressed="true"]')?.focus();
      });
      button.append(project.name, element('span', joined(project) ? '서버 ' + project.vms + '대' : project.description));
      button.setAttribute('aria-pressed', String(project.name === state.project));
      return button;
    })];
  };
  byId('project-list').replaceChildren(...section(state.role === 'admin' ? '전체' : '참가 중', state.projects.filter(joined)),
    ...section('신청할 수 있는 프로젝트', state.projects.filter(project => !joined(project))));
}

function renderProject() {
  const project = currentProject();
  if (!project) return;
  const admin = state.role === 'admin';
  const expired = !project.role && ended(project.expires);
  const pending = state.requests.find(request => request.mine && request.status === 'pending' && request.project === project.name);
  byId('project-name').textContent = project.name;
  byId('project-description').textContent = project.description || '소개가 없습니다.';
  byId('project-role').textContent = project.role ? roleNames[project.role] + ', ' + untilText(project.expires)
    : expired ? '권한이 만료되었습니다. 다시 신청하세요.' : admin ? '시스템 관리자로 접속할 수 있습니다.' : '';
  byId('project-vms').hidden = !project.vms;
  byId('project-edit').hidden = byId('project-members').hidden = !project.manage;
  byId('project-leave').hidden = !project.role;
  byId('project-delete').hidden = !admin || project.vms > 0;
  byId('project-pending').hidden = !pending;
  byId('join-form').hidden = admin || Boolean(pending) || Boolean(project.role) && !project.expires;
  byId('join-title').textContent = project.role ? '기간 연장 신청' : '참가 신청';
  const shortcuts = state.shortcuts.filter(item => item.project === project.name);
  byId('project-shortcuts').replaceChildren(...shortcuts.map(item => shortcutItem(item, false)));
  byId('project-shortcuts-section').hidden = !shortcuts.length && !project.manage;
  byId('project-new-shortcut').hidden = !project.manage;
  byId('member-rows').replaceChildren();
  byId('members-empty').hidden = true;
  if (project.manage) loadMembers(project.name).catch(error => handleError('project-error', error));
}

const projectRoute = name => 'projects/' + encodeURIComponent(name);
const memberRoute = (project, username) => projectRoute(project) + '/members/' + encodeURIComponent(username);

async function loadMembers(name) {
  const members = await api(projectRoute(name) + '/members');
  if (state.project !== name) return;
  byId('members-empty').hidden = members.length > 0;
  byId('member-rows').replaceChildren(...members.map(member => {
    const row = element('tr');
    const person = element('td', member.name);
    person.append(element('span', [member.username, member.organization, member.active ? '' : '접속 불가'].filter(Boolean).join(', '), 'hint block'));
    const role = element('select');
    for (const [value, label] of Object.entries(roleNames)) role.append(new Option(label, value));
    role.value = member.role;
    role.setAttribute('aria-label', member.name + ' 역할');
    const days = element('select');
    days.append(new Option(untilText(member.expires), ''));
    for (const value of [...(member.expires ? [0] : []), 7, 30, 90]) days.append(new Option(value ? '오늘부터 ' + value + '일' : '기한 없음', value));
    days.setAttribute('aria-label', member.name + ' 권한 기간');
    const save = () => changeProject(() => api(memberRoute(name, member.username),
      { method: 'PUT', body: { role: role.value, ...(days.value === '' ? {} : { days: Number(days.value) }) } }), member.name + '의 권한을 저장했습니다.');
    role.addEventListener('change', save);
    days.addEventListener('change', save);
    const remove = action('제외', () => {
      if (window.confirm(member.name + '을(를) ' + name + '에서 제외할까요? 열린 접속이 종료됩니다.')) {
        changeProject(() => api(memberRoute(name, member.username), { method: 'DELETE' }), member.name + '을(를) 제외했습니다.');
      }
    });
    remove.className = 'danger';
    const cells = [role, days, remove].map(control => { const cell = element('td'); cell.append(control); return cell; });
    row.append(person, ...cells);
    return row;
  }));
}

async function changeProject(change, done) {
  showMessage('project-error', '');
  showMessage('project-message', '');
  let ok = false;
  try {
    await change();
    ok = true;
    showMessage('project-message', done);
  } catch (error) {
    handleError('project-error', error);
  }
  if (!state.role) return false;
  accessSnapshot = accessSnapshot && ' '; // Redraw even when only the member list changed.
  await loadAccess().catch(error => handleError('project-error', error));
  return ok;
}

byId('join-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const body = { project: state.project, reason: form.elements.reason.value, days: Number(form.elements.days.value) };
  if (await changeProject(() => api('requests', { method: 'POST', body }), '신청했습니다. 프로젝트 관리자가 승인하면 접속할 수 있습니다.')) form.reset();
});
byId('member-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const username = form.elements.username.value.trim();
  const body = { role: form.elements.role.value, days: Number(form.elements.days.value) };
  if (await changeProject(() => api(memberRoute(state.project, username), { method: 'PUT', body }), username + '을(를) 추가했습니다.')) form.reset();
});
byId('project-cancel').addEventListener('click', () => {
  cancelRequest(state.requests.find(request => request.mine && request.status === 'pending' && request.project === state.project), 'project-error');
});
byId('project-leave').addEventListener('click', () => {
  if (window.confirm(state.project + '에서 나갈까요? 이 프로젝트의 서버에 접속할 수 없게 됩니다.')) {
    changeProject(() => api(memberRoute(state.project, state.me), { method: 'DELETE' }), '프로젝트에서 나갔습니다.');
  }
});
byId('project-delete').addEventListener('click', () => {
  if (window.confirm(state.project + ' 프로젝트를 삭제할까요? 멤버와 대기 중인 신청도 삭제됩니다.')) {
    changeProject(() => api(projectRoute(state.project), { method: 'DELETE' }), '프로젝트를 삭제했습니다.');
  }
});
byId('project-vms').addEventListener('click', () => {
  showServers(state.project);
});

function openProjectForm(project) {
  projectForm.reset();
  projectForm.dataset.previous = project?.name || '';
  projectForm.elements.name.value = project?.name || '';
  projectForm.elements.name.readOnly = Boolean(project) && state.role !== 'admin';
  projectForm.elements.description.value = project?.description || '';
  projectForm.elements.accepting.checked = project ? project.accepting : true;
  byId('project-title').textContent = project ? '프로젝트 설정' : '프로젝트 생성';
  byId('project-save').textContent = project ? '저장' : '생성';
  showMessage('project-form-error', '');
  projectDialog.showModal();
}
byId('new-project').addEventListener('click', () => openProjectForm());
byId('project-edit').addEventListener('click', () => openProjectForm(currentProject()));
projectForm.addEventListener('submit', async event => {
  event.preventDefault();
  const previous = projectForm.dataset.previous;
  const { name, description, accepting } = projectForm.elements;
  const body = { name: name.value.trim(), description: description.value.replace(/\s+/g, ' ').trim(), accepting: accepting.checked };
  const save = byId('project-save');
  save.disabled = true;
  try {
    await api(previous ? projectRoute(previous) : 'projects', { method: previous ? 'PUT' : 'POST', body });
    projectDialog.close();
    await loadAccess();
    state.project = body.name;
    renderProjectList();
    renderProject();
    if (previous && previous !== body.name) await refresh();
    showMessage('project-message', previous ? '설정을 저장했습니다.' : '프로젝트를 만들었습니다. 서버 등록에서 이 프로젝트를 선택할 수 있습니다.');
  } catch (error) {
    handleError(projectDialog.open ? 'project-form-error' : 'project-error', error);
  } finally {
    save.disabled = false;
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
  if (!window.confirm(`‘${name}’ 그룹을 삭제할까요? 소속 서버는 ‘미분류’로 이동합니다.`)) return;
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

const jumpName = vm => state.vms.find(item => item.id === vm.jump)?.alias || '관리자가 지정한 서버';

function openEditor(vm, host) {
  if (vmMutationPending) return;
  state.editId = vm?.id || '';
  vmForm.reset();
  byId('password-hint').textContent = vm
    ? '기존 비밀번호나 키를 유지하려면 비워 두세요. 주소, 포트, 계정, 인증 방식 또는 점프 호스트를 바꾸면 다시 입력해야 합니다.'
    : '암호화해 저장하고 이 서버에 접속할 때 사용합니다.';
  showMessage('vm-error', '');
  const spaces = vmForm.elements.workspace;
  spaces.replaceChildren(...managedProjects().sort((a, b) => a.localeCompare(b, 'ko')).map(name => new Option(name)));
  // One hop only: a VM that is reached through another, or that others go through, cannot be combined further.
  const jumps = vmForm.elements.jump;
  const reused = vm && state.vms.some(item => item.jump === vm.id);
  const hosts = reused ? [] : state.vms.filter(item => item.id !== vm?.id && !item.jump && managesVM(item)).map(item => new Option(item.alias, item.id));
  jumps.replaceChildren(new Option('없음, 직접 접속', ''), ...hosts);
  if (vm?.jump && !hosts.some(option => option.value === vm.jump)) jumps.append(new Option(jumpName(vm), vm.jump));
  jumps.value = vm?.jump || '';
  byId('jump-hint').textContent = reused ? '다른 서버의 점프 호스트로 쓰고 있어 직접 접속만 할 수 있습니다.' : 'Infra Console에서 바로 닿지 않는 서버라면 거쳐 갈 서버를 고르세요.';
  byId('delete-vm').hidden = !vm;
  byId('vm-title').textContent = vm ? '서버 편집' : '서버 등록';
  byId('vm-save').textContent = vm ? '저장' : '등록';
  if (vm) {
    for (const field of ['alias', 'address', 'port', 'username', 'group', 'env', 'hostsIp','owner','notes','vpnAddress']) {
      vmForm.elements[field].value = vm[field] || '';
    }
    spaces.value = projectOf(vm);
    vmForm.elements.tags.value = vm.tags.join(', ');
    vmForm.elements.skipHosts.checked = Boolean(vm.skipHosts);
  } else {
    const chosen = byId('space-filter').value;
    if (managedProjects().includes(chosen)) spaces.value = chosen;
    vmForm.elements.group.value = state.group || ungrouped;
    if (host) {
      vmForm.elements.alias.value = host.alias;
      vmForm.elements.address.value = host.ip;
      vmForm.elements.skipHosts.checked = true;
    }
  }
  vmForm.elements.auth.value = vm?.auth || '';
  vmForm.dataset.auth = vm ? vm.auth || '' : 'new';
  updateAuth(vmForm);
  byId('vm-more').open = Boolean(vm && (vm.owner || vm.notes || vm.vpnAddress || vm.hostsIp || vm.tags.length || vm.skipHosts));
  vmDialog.showModal();
}

// Shows the fields of the chosen login method and clears the others, so a hidden secret is never sent.
function updateAuth(form) {
  const auth = form.elements.auth.value;
  const required = form.dataset.auth !== auth;
  for (const field of form.querySelectorAll('[data-auth]')) {
    field.hidden = field.dataset.auth !== auth;
    for (const input of field.querySelectorAll('input, textarea')) {
      if (field.hidden) input.value = '';
      input.required = required && !field.hidden && !['sshPassphrase', ''].includes(input.name);
    }
  }
}
for (const form of [vmForm, byId('private-form')]) {
  form.elements.auth.addEventListener('change', () => updateAuth(form));
  form.querySelector('.key-file').addEventListener('change', async event => {
    const [file] = event.target.files;
    if (file && file.size <= 16384) form.elements.sshKey.value = await file.text();
    else if (file) form.elements.sshKey.value = '';
    event.target.setCustomValidity(file?.size > 16384 ? '16KB 이하의 개인 키 파일을 선택하세요.' : '');
    event.target.reportValidity();
  });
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
  vmForm.reset();
  vmDialog.close();
  try {
    await Promise.all([refresh(), loadAccess()]);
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

const dock = byId('terminal-dock');
const terminals = [];
let activeTerminal = null;

function layoutDock() {
  const open = terminals.length > 0;
  const collapsed = dock.classList.contains('collapsed');
  const large = dock.classList.contains('large');
  dock.hidden = !open;
  document.body.classList.toggle('dock-open', open);
  const height = collapsed ? 'var(--dock-bar)' : large ? '100dvh' : 'min(52dvh, 560px)';
  document.documentElement.style.setProperty('--dock-height', height);
  byId('terminal-toggle').textContent = collapsed ? '펼치기' : '접기';
  byId('terminal-toggle').setAttribute('aria-expanded', String(!collapsed));
  byId('terminal-size').textContent = large ? '작게' : '크게';
  byId('terminal-size').hidden = collapsed;
  byId('terminal-reconnect').hidden = !activeTerminal || activeTerminal.state !== 'closed';
  byId('terminal-status').textContent = activeTerminal?.message || '';
}

function setTerminalState(item, state, message) {
  item.state = state;
  item.message = message;
  item.wrap.dataset.state = state;
  item.terminal.options.disableStdin = state !== 'ready';
  layoutDock();
}

function activateTerminal(item, focus = true) {
  activeTerminal = item;
  for (const other of terminals) {
    const active = other === item;
    other.panel.hidden = !active;
    other.wrap.classList.toggle('active', active);
    other.tab.setAttribute('aria-selected', String(active));
    other.tab.tabIndex = active ? 0 : -1;
  }
  layoutDock();
  if (item && !dock.classList.contains('collapsed')) {
    item.resize();
    item.wrap.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    if (focus) item.terminal.focus();
  }
}

function openTerminal(vm, network = '') {
  closeSheet();
  if (!window.Terminal || !window.FitAddon) {
    showMessage('page-error', '터미널 파일을 불러오지 못했습니다. 서버에서 npm ci를 실행하세요.');
    return;
  }
  const same = terminals.filter(item => item.vm.id === vm.id).length;
  const name = vm.alias + (network ? ' (VPN)' : '') + (same ? ' #' + (Math.max(...terminals.filter(item => item.vm.id === vm.id).map(item => item.number)) + 1) : '');
  const id = 'terminal-' + crypto.getRandomValues(new Uint32Array(1))[0];
  const panel = element('div', '', 'terminal-view');
  panel.id = id;
  panel.setAttribute('role', 'tabpanel');
  panel.setAttribute('aria-label', name);
  byId('terminal-panels').append(panel);
  const terminal = new window.Terminal({
    cursorBlink: true, scrollback: 4000, fontSize: 14, convertEol: false, disableStdin: true,
    theme: { background: '#10181b', foreground: '#e6eeee', cursor: '#82d0ba' },
  });
  const fit = new window.FitAddon.FitAddon();
  const item = { vm, network, panel, terminal, socket: null, state: 'connecting', message: '',
    number: same ? Number(name.split('#').pop()) : 1 };
  item.resize = () => {
    if (panel.hidden || !panel.clientWidth || !panel.clientHeight) return;
    fit.fit();
    if (item.state === 'ready') item.socket.send(JSON.stringify({ cols: terminal.cols, rows: terminal.rows }));
  };
  const send = bytes => {
    if (item.state !== 'ready' || item.socket.readyState !== WebSocket.OPEN) return;
    for (let offset = 0; offset < bytes.length; offset += 32768) item.socket.send(bytes.subarray(offset, offset + 32768));
  };
  const encoder = new TextEncoder();
  terminal.onData(data => send(encoder.encode(data)));
  terminal.onBinary(data => send(Uint8Array.from(data, char => char.charCodeAt(0))));
  item.wrap = element('div', '', 'dock-tab');
  item.wrap.setAttribute('role', 'presentation');
  item.tab = action(name, () => { dock.classList.remove('collapsed'); activateTerminal(item); });
  item.tab.append(...envBadge(vm));
  item.tab.setAttribute('role', 'tab');
  item.tab.setAttribute('aria-controls', id);
  const close = action('×', () => closeTerminal(item));
  close.className = 'tab-close';
  close.setAttribute('aria-label', name + ' 터미널 닫기');
  item.wrap.append(item.tab, close);
  byId('terminal-tabs').append(item.wrap);
  terminals.push(item);
  dock.classList.remove('collapsed');
  layoutDock();
  terminal.loadAddon(fit);
  terminal.open(panel);
  item.observer = new ResizeObserver(item.resize);
  item.observer.observe(panel);
  activateTerminal(item);
  connectTerminal(item);
}

function connectTerminal(item) {
  const target = new URL('/api/vms/' + item.vm.id + '/terminal', window.location.href);
  target.searchParams.set('network', item.network);
  target.protocol = target.protocol === 'https:' ? 'wss:' : 'ws:';
  const socket = new WebSocket(target);
  socket.binaryType = 'arraybuffer';
  item.socket = socket;
  setTerminalState(item, 'connecting', '연결 중…');
  socket.addEventListener('message', event => {
    if (item.socket !== socket) return;
    if (event.data instanceof ArrayBuffer) {
      item.terminal.write(new Uint8Array(event.data));
      return;
    }
    const status = JSON.parse(event.data);
    setTerminalState(item, status.state === 'ready' ? 'ready' : 'closed', status.message);
    if (item.state !== 'ready') return;
    item.resize();
    state.uses.set(item.vm.id, { favorite: false, ...state.uses.get(item.vm.id), id: item.vm.id, connected: new Date().toISOString() });
    renderHomeServers();
  });
  socket.addEventListener('close', () => {
    if (item.socket !== socket || item.state === 'closed') return;
    setTerminalState(item, 'closed', item.state === 'ready' ? '연결이 끊어졌습니다.' : '서버에 연결할 수 없습니다. 로그인과 서버 상태를 확인하세요.');
  });
}

function closeTerminal(item) {
  const index = terminals.indexOf(item);
  if (index < 0) return;
  const { socket } = item;
  item.socket = null;
  socket.close();
  item.observer.disconnect();
  item.terminal.dispose();
  item.panel.remove();
  item.wrap.remove();
  terminals.splice(index, 1);
  if (!terminals.length) dock.classList.remove('large', 'collapsed');
  if (activeTerminal === item) activateTerminal(terminals[Math.min(index, terminals.length - 1)] || null);
  else layoutDock();
}

byId('terminal-tabs').addEventListener('keydown', event => {
  const step = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
  if (!step || event.target.getAttribute('role') !== 'tab') return;
  event.preventDefault();
  const next = terminals[(terminals.indexOf(activeTerminal) + step + terminals.length) % terminals.length];
  activateTerminal(next, false);
  next.tab.focus();
});
byId('terminal-reconnect').addEventListener('click', () => {
  activeTerminal.terminal.write('\r\n');
  connectTerminal(activeTerminal);
  activeTerminal.terminal.focus();
});
byId('terminal-toggle').addEventListener('click', () => {
  dock.classList.toggle('collapsed');
  activateTerminal(activeTerminal);
});
byId('terminal-size').addEventListener('click', () => {
  dock.classList.toggle('large');
  activateTerminal(activeTerminal);
});
window.addEventListener('beforeunload', event => {
  if (terminals.some(item => item.state === 'ready')) event.preventDefault();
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
byId('env-filter').onchange=render;
byId('filter-favorite').onclick=byId('filter-failed').onclick;
async function loadAudit() {
  const entries = await api('audit');
  if (byId('audit-page').hidden || byId('workspace').hidden) return;
  auditEntries = entries;
  byId('audit-error').textContent = '';
  renderAudit();
}
function renderAudit() {
  const query = byId('audit-search').value.trim().toLocaleLowerCase();
  const rows = auditEntries.filter(item => [item.action, item.target, item.actor].some(value => value.toLocaleLowerCase().includes(query)));
  byId('audit-rows').replaceChildren(...rows.map(item => {
    const row = element('tr');
    row.append(element('td', item.action), element('td', item.target), element('td', item.actor), element('td', new Date(item.at).toLocaleString('ko-KR')));
    return row;
  }));
  byId('audit-empty').hidden = rows.length > 0;
  byId('audit-empty').textContent = auditEntries.length ? '검색 조건에 맞는 기록이 없습니다.' : '작업 기록이 없습니다.';
}
byId('audit-search').oninput = renderAudit;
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
 byId('env-filter').value='';
 for(const id of ['filter-failed','filter-favorite'])byId(id).setAttribute('aria-pressed','false');
 render();search.focus();
};
function renderDetail() {
  const vm = state.vms.find(item => item.id === state.selected);
  byId('detail').hidden = !vm;
  if (!vm) return;
  const check = checkState(vm);
  const checkedAt = state.checks?.vms?.[vm.id]?.checkedAt;
  byId('detail-title').replaceChildren(vm.alias, ...envBadge(vm));
  byId('detail-status').textContent = check.label + (checkedAt ? ', ' + new Date(checkedAt).toLocaleTimeString('ko-KR') + ' 확인' : '');
  showMessage('detail-advice', check.advice);
  byId('network-field').hidden = !vm.vpnAddress;
  byId('detail-edit').hidden = byId('host-key-section').hidden = !managesVM(vm);
  byId('detail-command').textContent = 'infra-admin ' + vm.alias;
  const values = [['SSH 주소', sshAddress(vm)], ['인증', vm.auth === 'key' ? 'SSH 키' : '비밀번호'], ['그룹', vm.group],
    ['프로젝트', projectOf(vm)], ['환경', envNames[vm.env]], ['태그', vm.tags.join(', ')], ['담당자', vm.owner], ['점프 호스트', vm.jump && jumpName(vm)], ['VPN 주소', vm.vpnAddress], ['메모', vm.notes]];
  byId('detail-values').replaceChildren(...values.filter(([, value]) => value).flatMap(([label, value]) => [element('dt', label), element('dd', value)]));
}
const selectedVM = () => state.vms.find(vm => vm.id === state.selected);
byId('detail-connect').onclick = () => openTerminal(selectedVM(), selectedVM().vpnAddress ? byId('detail-network').value : '');
byId('detail-edit').onclick = () => openEditor(selectedVM());
byId('detail-close').onclick = closeSheet;
document.addEventListener('keydown', event => {
  if (byId('workspace').hidden || byId('vm-page').hidden || document.querySelector('dialog[open]') || event.isComposing) return;
  if (event.key === 'Escape') closeSheet();
  const typing = event.target.closest('input, select, textarea, .dock');
  if (event.key === '/' && !typing && !event.metaKey && !event.ctrlKey) {
    event.preventDefault();
    search.focus();
    search.select();
    return;
  }
  const picking = event.target === search || event.target.classList?.contains('vm-pick');
  const step = { ArrowUp: -1, ArrowDown: 1 }[event.key];
  if (!picking || !state.visible?.length) return;
  if (step) {
    event.preventDefault();
    const index = state.visible.findIndex(vm => vm.id === state.selected) + step;
    selectVM(state.visible[Math.max(0, Math.min(index, state.visible.length - 1))].id);
    const pick = document.querySelector('.vm-item.selected .vm-pick');
    pick.scrollIntoView({ block: 'nearest' });
    if (event.target !== search) pick.focus();
  } else if (event.key === 'Enter' && selectedVM() && (event.target === search || wide.matches)) {
    event.preventDefault();
    openTerminal(selectedVM());
  }
});
async function changePrivate(remove){
 const form=byId('private-form');
 try{await api('vms/'+form.dataset.vm+'/personal',remove?{method:'DELETE'}:{method:'PUT',body:Object.fromEntries(new FormData(form))});
 form.reset();updateAuth(form);byId('private-message').textContent=remove?'다음 접속부터 기본 계정을 사용합니다.':'다음 접속부터 내 SSH 계정을 사용합니다.';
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
