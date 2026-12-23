// V3, lite. Второе мероприятие, по 1000 нумерованных мест в двух секторах.
// Запуск из soldout: k6 run k6/v3.js
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { Counter, Rate } from 'k6/metrics';
import { BASE_URL, uuid } from './lib.js';

const event = '10000000-0000-4000-8000-000000000002';
const sizes = [2, 2, 2, 2, 2, 3, 3, 3, 4, 4];
const serverErrors = new Rate('v3_5xx');
const completed = new Rate('v3_completed');
const purchases = new Counter('v3_purchases');
const attempts = new Counter('v3_attempts');

export const options = {
  scenarios: {
    friends: {
      executor: 'constant-arrival-rate', rate: 20, timeUnit: '1s',
      duration: '30s', preAllocatedVUs: 30, maxVUs: 60,
    },
  },
  thresholds: {
    'http_req_duration{name:queue_join}': ['p(99)<100'],
    'http_req_duration{name:group}': ['p(99)<300'],
    'http_req_duration{name:order}': ['p(99)<500'],
    'http_req_duration{name:pay}': ['p(99)<800'],
    'http_req_duration{name:tickets}': ['p(99)<500'],
    v3_5xx: ['rate==0'], http_req_failed: ['rate==0'], checks: ['rate==1'],
    v3_completed: ['rate>=0.95'], v3_purchases: ['count>=570'],
    v3_attempts: ['count>=600'], dropped_iterations: ['count==0'],
  },
  summaryTrendStats: ['avg', 'p(50)', 'p(95)', 'p(99)', 'max'],
};

function request(name, method, path, body, headers = {}) {
  const res = http.request(method, BASE_URL + path, body ? JSON.stringify(body) : null, {
    headers: { 'Content-Type': 'application/json', ...headers }, tags: { name },
  });
  serverErrors.add(res.status >= 500 && res.status < 600);
  return res;
}

function purchase() {
  const i = exec.scenario.iterationInTest;
  const sector = i % 2 + 1;
  const sectorId = '30000000-0000-4000-8000-' + (2000 + sector).toString(16).padStart(12, '0');
  const size = sizes[Math.floor(i / 2) % sizes.length];
  const user = uuid();
  const join = request('queue_join', 'POST', '/v1/events/' + event + '/queue/join', { user_id: user });
  if (!check(join, { 'получен допуск': r => r.status === 200 && !!r.json('token') })) return false;

  const res = request('group', 'POST', '/v1/holds/group', {
    event_id: event, user_id: user, sector_id: sectorId, size,
  }, { 'X-Admission-Token': join.json('token'), 'Idempotency-Key': uuid() });
  if (res.status === 409) {
    check(res, { 'ожидаемый конфликт': r => ['no_adjacent_seats', 'group_busy'].includes(r.json('error.code')) });
    return false;
  }
  if (!check(res, { 'бронь создана': r => r.status === 201 })) return false;
  const g = res.json();
  // Только для детерминированного seed стенда. В приложении ID не определяют соседство.
  const first = 4000 + (sector - 1) * 1000 + (g.row_no - 1) * 50 + g.first_no;
  if (!check(g, { 'полный отрезок': x => x.sector_id === sectorId && x.row_no >= 1 && x.row_no <= 20 &&
    x.first_no >= 1 && x.first_no + size - 1 <= 50 && x.hold_ids.length === size &&
    new Set(x.hold_ids).size === size && x.seat_ids.length === size && x.seat_ids.every((id, j) => id === first + j) })) return false;

  const order = request('order', 'POST', '/v1/orders', { user_id: user, hold_ids: g.hold_ids }, { 'Idempotency-Key': uuid() });
  if (!check(order, { 'заказ создан': r => r.status === 201 && !!r.json('id') })) return false;
  const orderId = order.json('id');
  const paid = request('pay', 'POST', '/v1/orders/' + orderId + '/pay', null, { 'Idempotency-Key': uuid() });
  if (!check(paid, { 'заказ оплачен': r => r.status === 200 && r.json('status') === 'paid' })) return false;
  const result = request('tickets', 'GET', '/v1/users/' + user + '/tickets');
  return check(result, { 'билеты на все выбранные места': r => {
    if (r.status !== 200) return false;
    const tickets = r.json('tickets') || [];
    return tickets.length === size && g.seat_ids.every(id => tickets.some(t => t.order_id === orderId && t.seat_id === id));
  } });
}

export default function () {
  attempts.add(1);
  let ok = false;
  try { ok = purchase(); } finally {
    completed.add(ok);
    purchases.add(ok ? 1 : 0);
  }
}
