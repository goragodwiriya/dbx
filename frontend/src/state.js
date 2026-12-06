// What the whole window shares: saved connections, which are open, settings.
import { call } from './api.js';
import { emit } from './util.js';

export const state = {
  info: {},
  settings: {},
  conns: [], // ConnView[]
  live: new Map(), // id -> {version, databases, stateful, readOnly, driver}
};

export const conn = (id) => state.conns.find((c) => c.id === id);
export const live = (id) => state.live.get(id);

export async function loadConnections() {
  state.conns = (await call('Connections')) || [];
  state.conns.sort((a, b) => (a.group || '').localeCompare(b.group || '', 'th') || a.name.localeCompare(b.name, 'th'));
  for (const id of [...state.live.keys()]) if (!conn(id)) state.live.delete(id);
  emit('conns');
}

const connecting = new Map();

/** connect opens a connection once; parallel callers share the attempt. */
export function connect(id) {
  if (state.live.has(id)) return Promise.resolve(state.live.get(id));
  if (connecting.has(id)) return connecting.get(id);
  const p = call('Connect', id).then((r) => {
    connecting.delete(id);
    state.live.set(id, r);
    emit('live', id);
    return r;
  }).finally(() => {
    if (connecting.get(id) === p) {
      connecting.delete(id);
      emit('live', id); // a failed attempt: drop the spinner
    }
  });
  connecting.set(id, p);
  emit('connecting', id);
  return p;
}

export const isConnecting = (id) => connecting.has(id);

export async function disconnect(id) {
  await call('Disconnect', id);
  state.live.delete(id);
  emit('live', id);
}

export async function refreshDatabases(id) {
  const l = state.live.get(id);
  if (!l) return;
  l.databases = await call('Databases', id);
  emit('live', id);
}

export async function saveSetting(key, value) {
  state.settings[key] = value;
  try {
    await call('SaveSettings', { [key]: value });
  } catch {
    /* settings are a nicety */
  }
}

export function setting(key, def) {
  return key in state.settings ? state.settings[key] : def;
}

/** SQL identifier quoting per engine, for text the UI writes for the user. */
export function quoteIdent(driver, name) {
  if (driver === 'mysql') return '`' + name.replace(/`/g, '``') + '`';
  if (driver === 'mssql') return '[' + name.replace(/]/g, ']]') + ']';
  return '"' + name.replace(/"/g, '""') + '"';
}

/** Engines that keep tables in schemas, and the schema left unnamed. */
export const defaultSchema = { postgres: 'public', mssql: 'dbo' };
export const hasSchemas = (driver) => !!defaultSchema[driver];
export const isDefaultSchema = (s) => !s || s === 'public' || s === 'dbo';
/** schema.name for display, leaving out the default schema. */
export const displayName = (o) => (isDefaultSchema(o.schema) ? '' : o.schema + '.') + o.name;

export function quoteLit(v) {
  if (v === null || v === undefined) return 'NULL';
  return "'" + String(v).replace(/'/g, "''") + "'";
}

/** Qualified name of a table for a SELECT the user will see. */
const RESERVED = new Set(('all alter analyze and any array as asc between both by case cast check collate column constraint create cross current_date current_time current_timestamp current_user database default delete desc distinct div do drop else end except exists false fetch for foreign from full grant group having if in index inner insert interval intersect into is join key keys leading left like limit lock match mod natural not null of offset on or order outer partition primary range rank read references regexp rename replace right row rows schema select session_user set show some table then to trailing true union unique update usage user using values when where window with write').split(' '));

export function qualified(driver, schema, name) {
  const q = (n) => (/^[a-z_][a-z0-9_]*$/.test(n) && !RESERVED.has(n) ? n : quoteIdent(driver, n));
  if (hasSchemas(driver) && schema && schema !== defaultSchema[driver]) return q(schema) + '.' + q(name);
  return q(name);
}

export const systemDatabases = {
  mysql: ['information_schema', 'mysql', 'performance_schema', 'sys'],
  postgres: ['template0', 'template1'],
  sqlite: [],
  mssql: ['master', 'model', 'msdb', 'tempdb'],
};
