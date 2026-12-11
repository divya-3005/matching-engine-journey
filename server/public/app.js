const SYMBOLS = ['AAPL', 'TSLA', 'BTC-USD'];
const REFERENCE_PRICES = { AAPL: '150.00', TSLA: '240.00', 'BTC-USD': '64000.00' };
const CANDLE_MS = 15000;
const MAX_CANDLES = 80;

const emptyStats = () => ({ high: null, low: null, volume: 0, count: 0, open: null, last: null });

const state = {
  symbol: 'AAPL',
  side: 0, // 0 = Buy, 1 = Sell
  type: 0, // 0 = Limit, 1 = Market
  myOrders: [],
  earlyFills: new Map(),
  trades: Object.fromEntries(SYMBOLS.map(s => [s, []])),
  stats: Object.fromEntries(SYMBOLS.map(s => [s, emptyStats()])),
  candles: Object.fromEntries(SYMBOLS.map(s => [s, []])),
  ws: null,
  botRunning: false,
  hover: null,
};

const el = id => document.getElementById(id);

const ui = {
  symbolTabs: el('symbolTabs'),
  activeSymbolTag: el('activeSymbolTag'),
  orderForm: el('orderForm'),
  btnSideBuy: el('btnSideBuy'),
  btnSideSell: el('btnSideSell'),
  btnTypeLimit: el('btnTypeLimit'),
  btnTypeMarket: el('btnTypeMarket'),
  priceGroup: el('priceGroup'),
  inputPrice: el('inputPrice'),
  inputAmount: el('inputAmount'),
  orderTotal: el('orderTotal'),
  btnSubmitOrder: el('btnSubmitOrder'),
  ordersTableBody: el('ordersTableBody'),
  openOrdersCount: el('openOrdersCount'),
  asksContainer: el('asksContainer'),
  bidsContainer: el('bidsContainer'),
  spreadText: el('spreadText'),
  midLastPrice: el('midLastPrice'),
  tradesStream: el('tradesStream'),
  canvas: el('priceChartCanvas'),
  ohlcText: el('ohlcText'),
  btnResetMarket: el('btnResetMarket'),
  btnToggleBot: el('btnToggleBot'),
  botLabel: el('botLabel'),
  wsStatus: el('wsStatus'),
  wsStatusText: el('wsStatusText'),
  statLast: el('statLast'),
  statChange: el('statChange'),
  statHigh: el('statHigh'),
  statLow: el('statLow'),
  statVolume: el('statVolume'),
  statMatches: el('statMatches'),
};

function usd(v) {
  if (v === null || v === undefined) return '—';
  return `$${v.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

function tradeKey(symbol, t) {
  return `${symbol}:${t.maker_order_id}:${t.taker_order_id}:${t.price}:${t.amount}:${t.timestamp}`;
}

function recordTrade(symbol, trade) {
  const list = state.trades[symbol];
  const key = tradeKey(symbol, trade);
  if (list.some(t => tradeKey(symbol, t) === key)) return;

  list.unshift(trade);
  if (list.length > 50) list.pop();

  const s = state.stats[symbol];
  const p = trade.price / 100;
  if (s.open === null) s.open = p;
  s.last = p;
  s.high = s.high === null ? p : Math.max(s.high, p);
  s.low = s.low === null ? p : Math.min(s.low, p);
  s.volume += trade.amount;
  s.count += 1;

  const tabPrice = el(`tabPrice-${symbol}`);
  if (tabPrice) tabPrice.textContent = `$${p.toFixed(2)}`;
}

function updateCandle(symbol, price, amount, ts) {
  const list = state.candles[symbol];
  const bucket = Math.floor(ts / CANDLE_MS) * CANDLE_MS;
  const last = list[list.length - 1];

  if (last && last.time === bucket) {
    last.high = Math.max(last.high, price);
    last.low = Math.min(last.low, price);
    last.close = price;
    last.volume += amount;
  } else {
    list.push({ time: bucket, open: price, high: price, low: price, close: price, volume: amount });
    if (list.length > MAX_CANDLES) list.shift();
  }
}

function renderChart() {
  const canvas = ui.canvas;
  if (!canvas) return;
  const rect = canvas.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  const w = Math.floor(rect.width);
  const h = Math.floor(rect.height);
  if (!w || !h) return;

  if (canvas.width !== w * dpr || canvas.height !== h * dpr) {
    canvas.width = w * dpr;
    canvas.height = h * dpr;
  }

  const ctx = canvas.getContext('2d');
  ctx.resetTransform();
  ctx.scale(dpr, dpr);
  ctx.clearRect(0, 0, w, h);

  const list = state.candles[state.symbol];
  if (!list.length) {
    ui.ohlcText.textContent = '—';
    ctx.fillStyle = '#8b949e';
    ctx.font = '12px sans-serif';
    ctx.textAlign = 'center';
    ctx.fillText('Waiting for trades...', w / 2, h / 2);
    return;
  }

  const rightPad = 64;
  const chartW = w - rightPad;
  const volH = Math.max(32, Math.floor(h * 0.2));
  const priceH = h - volH - 12;

  let minP = Infinity;
  let maxP = -Infinity;
  let maxV = 1;
  for (const c of list) {
    if (c.low < minP) minP = c.low;
    if (c.high > maxP) maxP = c.high;
    if (c.volume > maxV) maxV = c.volume;
  }
  const pad = (maxP - minP) * 0.1 || (minP * 0.005 || 1);
  minP -= pad;
  maxP += pad;

  const toY = p => priceH - ((p - minP) / (maxP - minP)) * priceH;

  ctx.strokeStyle = 'rgba(255,255,255,0.05)';
  ctx.fillStyle = '#8b949e';
  ctx.font = '10px ui-monospace, monospace';
  ctx.textAlign = 'left';

  for (let i = 0; i <= 4; i++) {
    const y = (priceH / 4) * i;
    const p = maxP - (y / priceH) * (maxP - minP);
    ctx.beginPath();
    ctx.moveTo(0, y);
    ctx.lineTo(chartW, y);
    ctx.stroke();
    ctx.fillText(`$${p.toFixed(2)}`, chartW + 6, y + 3);
  }

  const slots = Math.max(list.length, 30);
  const slotW = chartW / slots;
  const barW = Math.max(2, slotW * 0.7);
  const startX = chartW - list.length * slotW;

  list.forEach((c, i) => {
    const x = startX + i * slotW + slotW / 2;
    const up = c.close >= c.open;
    const col = up ? '#22c55e' : '#ef4444';

    const vh = (c.volume / maxV) * (volH - 4);
    ctx.fillStyle = up ? 'rgba(34,197,94,0.25)' : 'rgba(239,68,68,0.25)';
    ctx.fillRect(x - barW / 2, h - 8 - vh, barW, vh);

    ctx.strokeStyle = col;
    ctx.lineWidth = 1.2;
    ctx.beginPath();
    ctx.moveTo(x, toY(c.high));
    ctx.lineTo(x, toY(c.low));
    ctx.stroke();

    const oy = toY(c.open);
    const cy = toY(c.close);
    ctx.fillStyle = col;
    ctx.fillRect(x - barW / 2, Math.min(oy, cy), barW, Math.max(1.5, Math.abs(cy - oy)));
  });

  let displayCandle = list[list.length - 1];
  if (state.hover && state.hover.x <= chartW) {
    ctx.strokeStyle = 'rgba(255,255,255,0.25)';
    ctx.setLineDash([3, 3]);
    ctx.beginPath();
    ctx.moveTo(state.hover.x, 0);
    ctx.lineTo(state.hover.x, h);
    ctx.moveTo(0, state.hover.y);
    ctx.lineTo(chartW, state.hover.y);
    ctx.stroke();
    ctx.setLineDash([]);

    const idx = Math.floor((state.hover.x - startX) / slotW);
    if (idx >= 0 && idx < list.length) displayCandle = list[idx];
  }

  ui.ohlcText.textContent = `O $${displayCandle.open.toFixed(2)}  H $${displayCandle.high.toFixed(2)}  L $${displayCandle.low.toFixed(2)}  C $${displayCandle.close.toFixed(2)}  V ${displayCandle.volume}`;
}

function renderStats() {
  const s = state.stats[state.symbol];
  ui.statLast.textContent = usd(s.last);
  ui.midLastPrice.textContent = s.last !== null ? `$${s.last.toFixed(2)}` : '—';
  ui.statHigh.textContent = usd(s.high);
  ui.statLow.textContent = usd(s.low);
  ui.statVolume.textContent = s.volume.toLocaleString();
  ui.statMatches.textContent = s.count.toLocaleString();

  if (s.open && s.last !== null) {
    const chg = ((s.last - s.open) / s.open) * 100;
    ui.statChange.textContent = `${chg >= 0 ? '+' : ''}${chg.toFixed(2)}%`;
    ui.statChange.className = chg >= 0 ? 'text-buy' : 'text-sell';
  } else {
    ui.statChange.textContent = '0.00%';
    ui.statChange.className = '';
  }
}

function renderTrades() {
  const list = state.trades[state.symbol];
  if (!list.length) {
    ui.tradesStream.innerHTML = '<div class="empty">Waiting for matches...</div>';
    return;
  }

  ui.tradesStream.innerHTML = list.map(t => {
    const isBuy = t.side === 0;
    const price = (t.price / 100).toFixed(2);
    const timeStr = new Date(t.timestamp).toTimeString().split(' ')[0];
    return `
      <div class="match-row">
        <span class="match-pair">
          <span class="badge ${isBuy ? 'buy' : 'sell'}">#${t.taker_order_id} ${isBuy ? 'B' : 'S'}</span>
          <span class="muted">&rarr;</span>
          <span class="badge maker">#${t.maker_order_id}</span>
        </span>
        <span class="${isBuy ? 'text-buy' : 'text-sell'}">$${price}</span>
        <span>${t.amount.toLocaleString()}</span>
        <span class="muted">${timeStr}</span>
      </div>
    `;
  }).join('');
}

function renderOrderBook(data) {
  const asks = (data.asks || []).slice(0, 14);
  const bids = (data.bids || []).slice(0, 14);

  let askCum = 0;
  const askLevels = asks.map(a => ({ ...a, cum: (askCum += a.volume) }));
  let bidCum = 0;
  const bidLevels = bids.map(b => ({ ...b, cum: (bidCum += b.volume) }));
  const maxCum = Math.max(askCum, bidCum, 1);

  const rowHTML = (lvl, side) => {
    const pct = Math.min(100, (lvl.cum / maxCum) * 100);
    const p = (lvl.price / 100).toFixed(2);
    return `
      <div class="book-row" data-price="${p}">
        <div class="depth-bar ${side}" style="width:${pct}%"></div>
        <span class="text-${side === 'ask' ? 'sell' : 'buy'}">$${p}</span>
        <span>${lvl.volume.toLocaleString()}</span>
        <span class="muted">${lvl.cum.toLocaleString()}</span>
      </div>
    `;
  };

  ui.asksContainer.innerHTML = askLevels.length
    ? askLevels.slice().reverse().map(a => rowHTML(a, 'ask')).join('')
    : '<div class="empty">No resting asks</div>';
  // Keep best ask anchored near the spread on compact viewports.
  ui.asksContainer.scrollTop = ui.asksContainer.scrollHeight;

  ui.bidsContainer.innerHTML = bidLevels.length
    ? bidLevels.map(b => rowHTML(b, 'bid')).join('')
    : '<div class="empty">No resting bids</div>';

  if (bidLevels.length && askLevels.length && askLevels[0].price > bidLevels[0].price) {
    const diff = (askLevels[0].price - bidLevels[0].price) / 100;
    const mid = (askLevels[0].price + bidLevels[0].price) / 2;
    const bps = ((askLevels[0].price - bidLevels[0].price) / mid) * 10000;
    ui.spreadText.textContent = `Spread $${diff.toFixed(2)} (${bps.toFixed(1)} bps)`;
  } else {
    ui.spreadText.textContent = 'Spread —';
  }
}

function renderOpenOrders() {
  const active = state.myOrders.filter(o => o.symbol === state.symbol);
  ui.openOrdersCount.textContent = active.length;
  if (!active.length) {
    ui.ordersTableBody.innerHTML = '<tr><td colspan="5" class="empty">No open orders</td></tr>';
    return;
  }

  ui.ordersTableBody.innerHTML = active.map(o => `
    <tr>
      <td>#${o.id}</td>
      <td class="${o.side === 0 ? 'text-buy' : 'text-sell'}">${o.side === 0 ? 'BUY' : 'SELL'}</td>
      <td>$${(o.price / 100).toFixed(2)}</td>
      <td>${o.amount.toLocaleString()}</td>
      <td><button class="cancel-btn" data-cancel-id="${o.id}">Cancel</button></td>
    </tr>
  `).join('');
}

async function fetchOrderBook() {
  try {
    const res = await fetch(`/orderbook?symbol=${state.symbol}`);
    if (res.ok) renderOrderBook(await res.json());
  } catch (e) {
    console.error('Order book fetch failed:', e);
  }
}

let refreshTimer = null;
function scheduleBookRefresh() {
  if (refreshTimer) return;
  refreshTimer = setTimeout(() => {
    refreshTimer = null;
    fetchOrderBook();
  }, 40);
}

function connectWebSocket() {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  ui.wsStatus.className = 'status-badge';
  ui.wsStatusText.textContent = 'Connecting';

  const ws = new WebSocket(`${proto}//${location.host}/ws`);
  state.ws = ws;

  ws.onopen = () => {
    ui.wsStatus.className = 'status-badge online';
    ui.wsStatusText.textContent = 'Live';
    fetchOrderBook();
  };

  ws.onmessage = evt => {
    try {
      handleEvent(JSON.parse(evt.data));
    } catch (e) {
      console.error('WS decode failed:', e);
    }
  };

  ws.onclose = () => {
    ui.wsStatus.className = 'status-badge offline';
    ui.wsStatusText.textContent = 'Reconnecting';
    setTimeout(connectWebSocket, 1500);
  };

  ws.onerror = () => ws.close();
}

function handleEvent(msg) {
  if (msg.type === 'trades') {
    const trades = msg.data || [];
    for (const t of trades) {
      recordTrade(msg.symbol, t);
      updateCandle(msg.symbol, t.price / 100, t.amount, t.timestamp || Date.now());
      if (msg.symbol === state.symbol) {
        const p = (t.price / 100).toFixed(2);
        const row = document.querySelector(`.book-row[data-price="${p}"]`);
        if (row) {
          row.classList.add('flash');
          setTimeout(() => row.classList.remove('flash'), 550);
        }
      }
    }
    applyMakerFills(trades);
    if (msg.symbol === state.symbol) {
      renderTrades();
      renderStats();
      renderChart();
    }
  } else if (msg.type === 'book_update' && msg.symbol === state.symbol) {
    scheduleBookRefresh();
  } else if (msg.type === 'order_cancelled') {
    state.myOrders = state.myOrders.filter(o => o.id !== msg.order_id);
    renderOpenOrders();
  } else if (msg.type === 'market_reset') {
    resetLocalState();
  }
}

function applyMakerFills(trades) {
  for (const t of trades) {
    const idx = state.myOrders.findIndex(o => o.id === t.maker_order_id);
    if (idx === -1) {
      state.earlyFills.set(t.maker_order_id, (state.earlyFills.get(t.maker_order_id) || 0) + t.amount);
      continue;
    }
    const rem = state.myOrders[idx].amount - t.amount;
    if (rem > 0) {
      state.myOrders[idx].amount = rem;
    } else {
      state.myOrders.splice(idx, 1);
    }
  }
  while (state.earlyFills.size > 100) {
    state.earlyFills.delete(state.earlyFills.keys().next().value);
  }
  renderOpenOrders();
}

function resetLocalState() {
  for (const sym of SYMBOLS) {
    state.stats[sym] = emptyStats();
    state.trades[sym] = [];
    state.candles[sym] = [];
    const tabPrice = el(`tabPrice-${sym}`);
    if (tabPrice) tabPrice.textContent = '—';
  }
  state.myOrders = [];
  state.earlyFills.clear();
  renderStats();
  renderTrades();
  renderOpenOrders();
  renderChart();
  fetchOrderBook();
}

function updateFormUI() {
  const sideLabel = state.side === 0 ? 'Buy' : 'Sell';
  const sideClass = state.side === 0 ? 'buy' : 'sell';

  ui.btnSideBuy.classList.toggle('active', state.side === 0);
  ui.btnSideSell.classList.toggle('active', state.side === 1);
  ui.btnTypeLimit.classList.toggle('active', state.type === 0);
  ui.btnTypeMarket.classList.toggle('active', state.type === 1);
  ui.priceGroup.style.display = state.type === 0 ? 'flex' : 'none';
  ui.inputPrice.required = state.type === 0;

  ui.btnSubmitOrder.textContent = `${sideLabel} ${state.symbol}`;
  ui.btnSubmitOrder.className = `submit-btn ${sideClass}`;

  if (state.type === 1) {
    ui.orderTotal.textContent = 'Market Price';
  } else {
    const p = parseFloat(ui.inputPrice.value) || 0;
    const q = parseInt(ui.inputAmount.value, 10) || 0;
    ui.orderTotal.textContent = usd(p * q);
  }
}

ui.btnSideBuy.addEventListener('click', () => { state.side = 0; updateFormUI(); });
ui.btnSideSell.addEventListener('click', () => { state.side = 1; updateFormUI(); });
ui.btnTypeLimit.addEventListener('click', () => { state.type = 0; updateFormUI(); });
ui.btnTypeMarket.addEventListener('click', () => { state.type = 1; updateFormUI(); });
ui.inputPrice.addEventListener('input', updateFormUI);
ui.inputAmount.addEventListener('input', updateFormUI);

document.querySelectorAll('.quick-qty button').forEach(btn => {
  btn.addEventListener('click', () => {
    ui.inputAmount.value = btn.dataset.qty;
    updateFormUI();
  });
});

ui.symbolTabs.addEventListener('click', e => {
  const tab = e.target.closest('.tab');
  if (!tab || tab.dataset.symbol === state.symbol) return;

  state.symbol = tab.dataset.symbol;
  ui.activeSymbolTag.textContent = state.symbol;
  document.querySelectorAll('.tab').forEach(t => t.classList.toggle('active', t === tab));
  ui.inputPrice.value = REFERENCE_PRICES[state.symbol];
  updateFormUI();
  renderStats();
  renderTrades();
  renderOpenOrders();
  renderChart();
  fetchOrderBook();
});

document.addEventListener('click', async e => {
  const row = e.target.closest('.book-row');
  if (row && row.dataset.price) {
    ui.inputPrice.value = row.dataset.price;
    if (state.type === 1) state.type = 0;
    updateFormUI();
    return;
  }

  const cancelBtn = e.target.closest('.cancel-btn');
  if (cancelBtn) {
    const id = cancelBtn.dataset.cancelId;
    cancelBtn.disabled = true;
    try {
      const res = await fetch(`/order?symbol=${state.symbol}&id=${id}`, { method: 'DELETE' });
      if (res.ok || res.status === 404) {
        state.myOrders = state.myOrders.filter(o => String(o.id) !== id);
        renderOpenOrders();
        scheduleBookRefresh();
      } else {
        alert(`Cancel failed: ${await res.text()}`);
      }
    } catch (err) {
      console.error('Cancel failed:', err);
    } finally {
      cancelBtn.disabled = false;
    }
  }
});

ui.orderForm.addEventListener('submit', async e => {
  e.preventDefault();
  const amount = parseInt(ui.inputAmount.value, 10);
  const price = parseFloat(ui.inputPrice.value);
  if (!(amount > 0) || (state.type === 0 && !(price > 0))) return;

  ui.btnSubmitOrder.disabled = true;
  try {
    const res = await fetch('/order', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        symbol: state.symbol,
        side: state.side,
        type: state.type,
        price: state.type === 0 ? Math.round(price * 100) : 0,
        amount,
      }),
    });
    if (!res.ok) {
      alert(`Order rejected: ${await res.text()}`);
      return;
    }
    const data = await res.json();
    if (data.status === 'RESTING' || data.status === 'PARTIALLY_FILLED_RESTING') {
      const early = state.earlyFills.get(data.order.id) || 0;
      state.earlyFills.delete(data.order.id);
      const remaining = data.remaining_amount - early;
      if (remaining > 0) {
        state.myOrders.unshift({
          id: data.order.id,
          symbol: data.order.symbol,
          side: data.order.side,
          price: data.order.price,
          amount: remaining,
        });
        renderOpenOrders();
      }
    }
    scheduleBookRefresh();
  } catch (err) {
    console.error('Submit failed:', err);
  } finally {
    ui.btnSubmitOrder.disabled = false;
    updateFormUI();
  }
});

ui.btnToggleBot.addEventListener('click', async () => {
  ui.btnToggleBot.disabled = true;
  try {
    const res = await fetch('/simulator/toggle', { method: 'POST' });
    if (res.ok) {
      const data = await res.json();
      state.botRunning = !!data.running;
      ui.btnToggleBot.classList.toggle('active', state.botRunning);
      ui.botLabel.textContent = state.botRunning ? 'Simulator: On' : 'Simulator: Paused';
    }
  } finally {
    ui.btnToggleBot.disabled = false;
  }
});

ui.btnResetMarket.addEventListener('click', async () => {
  ui.btnResetMarket.disabled = true;
  ui.btnResetMarket.textContent = 'Resetting...';
  try {
    const res = await fetch('/simulator/reset', { method: 'POST' });
    if (res.ok) resetLocalState();
  } finally {
    ui.btnResetMarket.disabled = false;
    ui.btnResetMarket.textContent = 'Reset';
  }
});

ui.canvas.addEventListener('mousemove', e => {
  const rect = ui.canvas.getBoundingClientRect();
  state.hover = { x: e.clientX - rect.left, y: e.clientY - rect.top };
  renderChart();
});

ui.canvas.addEventListener('mouseleave', () => {
  state.hover = null;
  renderChart();
});

window.addEventListener('resize', renderChart);

async function hydrateHistory(symbol) {
  try {
    const res = await fetch(`/trades?symbol=${symbol}&limit=40`);
    if (!res.ok) return;
    const data = await res.json();
    // Server returns trades chronologically (oldest -> newest); recordTrade unshifts newest first.
    for (const t of data.trades || []) {
      recordTrade(symbol, t);
      updateCandle(symbol, t.price / 100, t.amount, t.timestamp || Date.now());
    }
  } catch (e) {
    console.error('History fetch failed:', e);
  }
}

function init() {
  updateFormUI();
  renderStats();
  renderTrades();
  renderOpenOrders();
  renderChart();

  fetchOrderBook();
  connectWebSocket();

  fetch('/simulator/status')
    .then(r => (r.ok ? r.json() : null))
    .then(data => {
      if (!data) return;
      state.botRunning = !!data.running;
      ui.btnToggleBot.classList.toggle('active', state.botRunning);
      ui.botLabel.textContent = state.botRunning ? 'Simulator: On' : 'Simulator: Paused';
    })
    .catch(() => {});

  Promise.all(SYMBOLS.map(hydrateHistory)).then(() => {
    renderStats();
    renderTrades();
    renderChart();
  });
}

document.addEventListener('DOMContentLoaded', init);
