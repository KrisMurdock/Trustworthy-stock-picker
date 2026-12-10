"use strict";

(() => {
  const { byId, number, formatTime, el, show, requestJSON } = window.StockWatcher;
  const page = document.body.dataset.page;

  const errorText = (error) => {
    const message = String(error?.message || error || "");
    if (/not initialized|not enabled/i.test(message)) return "资讯库尚未初始化或未启用。请先运行 stock-watcher init-news 与 news-sync。";
    if (/timed out|timeout/i.test(message)) return "请求超时，请稍后重试。";
    if (/temporarily unavailable/i.test(message)) return "资讯数据暂时不可用，请稍后重试。";
    if (/stock not found|sector not found|news data is not initialized/i.test(message)) return "没有找到对应的资讯数据，请返回榜单选择其他股票或板块。";
    return message || "请求失败，请稍后重试。";
  };
  const scoreText = (value) => typeof value === "number" && Number.isFinite(value) ? value.toFixed(2) : "—";
  const scoreClass = (value) => value > 0.0001 ? "positive" : value < -0.0001 ? "negative" : "neutral";
  const preview = (kind, title, time) => {
    const box = el("div", `news-preview ${kind}${title ? "" : " empty"}`);
    box.append(el("span", "news-preview-label", kind === "positive" ? "利好" : "利空"));
    const titleElement = el("span", "news-preview-title", title || "暂无预览");
    if (title) titleElement.title = title;
    box.append(titleElement);
    if (time) box.append(el("span", "news-preview-time", formatTime(time)));
    return box;
  };

  function notify(message) {
    const toast = byId("news-toast");
    if (!toast) return;
    toast.textContent = message;
    toast.classList.add("show");
    clearTimeout(notify.timer);
    notify.timer = setTimeout(() => toast.classList.remove("show"), 1800);
  }

  function setRefreshState(button, busy, idleLabel) {
    if (!button) return;
    button.disabled = busy;
    button.setAttribute("aria-busy", String(busy));
    const label = button.querySelector("span");
    if (label) label.textContent = busy ? "刷新中…" : idleLabel;
  }

  const isAbort = (error) => error?.name === "AbortError";

  function bindRefresh(button, load) {
    button?.addEventListener("click", () => load(true));
  }

  function initBoard() {
    const state = new URLSearchParams(location.search);
    const view = {
      kind: state.get("kind") === "concept" ? "concept" : "industry",
      sector: state.get("sector") || "",
      sort: ["net", "positive", "negative"].includes(state.get("sort")) ? state.get("sort") : "net",
      query: state.get("query") || "",
      offset: Math.max(0, Number.parseInt(state.get("offset") || "0", 10) || 0),
      limit: 50,
      asOf: "",
      total: 0,
      sectors: [],
      loaded: false,
      controller: null,
      boardController: null,
    };
    const kindButtons = [...document.querySelectorAll(".news-kind-tab")];
    const search = byId("news-search");
    const sort = byId("news-sort");
    const refreshButton = byId("news-refresh");
    kindButtons.forEach((button) => {
      const active = button.dataset.kind === view.kind;
      button.classList.toggle("is-active", active);
      button.setAttribute("aria-selected", String(active));
    });
    search.value = view.query;
    sort.value = view.sort;
    let timer = 0;

    const syncURL = () => {
      const params = new URLSearchParams();
      params.set("kind", view.kind);
      if (view.sector) params.set("sector", view.sector);
      if (view.sort !== "net") params.set("sort", view.sort);
      if (view.query) params.set("query", view.query);
      if (view.offset > 0) params.set("offset", String(view.offset));
      history.replaceState(null, "", `/news?${params.toString()}`);
    };

    const showError = (error, keepContent = false) => {
      byId("news-error-message").textContent = errorText(error);
      show("news-error", true);
      if (!keepContent) show("news-content", false);
    };
    const clearError = () => show("news-error", false);

    async function loadStatus(signal) {
      try {
        const status = await requestJSON("/api/news/status", signal);
        view.asOf = status.as_of || "";
        byId("news-status-line").textContent = status.as_of
          ? `数据日期 ${status.as_of} · 股票 ${number(status.stocks)} · 信号 ${number(status.signals)} · 最近同步 ${status.last_synced_at ? formatTime(status.last_synced_at) : "—"}`
          : "资讯库已初始化，等待首轮 news-sync。";
      } catch (error) {
        throw error;
      }
    }

    async function loadSectors(signal) {
      const data = await requestJSON(`/api/news/sectors?kind=${encodeURIComponent(view.kind)}`, signal);
      view.sectors = Array.isArray(data.sectors) ? data.sectors : [];
      if (!view.sectors.some((sector) => sector.code === view.sector)) view.sector = view.sectors[0]?.code || "";
      renderSectors();
      byId("news-sector-count").textContent = number(view.sectors.length);
      show("news-sector-empty", view.sectors.length === 0);
      if (view.sectors.length === 0) {
        show("news-board-empty", true);
        show("news-pagination", false);
      }
    }

    function renderSectors() {
      const list = byId("news-sector-list");
      list.replaceChildren();
      for (const sector of view.sectors) {
        const button = el("button", `news-sector-item${sector.code === view.sector ? " is-active" : ""}`);
        button.type = "button";
        button.dataset.testid = "news-sector-item";
        button.dataset.sector = sector.code;
        button.setAttribute("aria-pressed", String(sector.code === view.sector));
        const text = el("span");
        text.append(el("strong", "", sector.name));
        text.append(el("small", "", `${sector.code} · ${number(sector.stock_count)} 只`));
        const counts = el("span", "news-sector-counts");
        counts.append(el("span", "pos", `利好 ${number(sector.positive_count)}`));
        counts.append(el("span", "neg", `利空 ${number(sector.negative_count)}`));
        button.append(text, counts);
        button.addEventListener("click", () => {
          if (view.sector === sector.code) return;
          view.sector = sector.code;
          view.offset = 0;
          syncURL();
          renderSectors();
          loadBoard();
        });
        list.append(button);
      }
    }

    async function loadBoard() {
      view.boardController?.abort();
      const controller = new AbortController();
      view.boardController = controller;
      if (!view.sector) {
        byId("news-board-title").textContent = "股票榜单";
        byId("news-board-meta").textContent = "暂无可选板块。";
        show("news-board-loading", false);
        return true;
      }
      show("news-board-loading", true);
      show("news-board-empty", false);
      try {
        const params = new URLSearchParams({ sector: view.sector, kind: view.kind, sort: view.sort, offset: String(view.offset), limit: String(view.limit) });
        if (view.query) params.set("query", view.query);
        const data = await requestJSON(`/api/news/board?${params.toString()}`, controller.signal);
        if (controller.signal.aborted) return false;
        view.total = data.total || 0;
        byId("news-board-title").textContent = data.sector?.name || "股票榜单";
        byId("news-board-meta").textContent = `${data.sector?.name || "板块"} · 共 ${number(data.total)} 只 · 数据日期 ${data.as_of || view.asOf || "—"} · ${sortLabel(view.sort)}`;
        renderBoard(Array.isArray(data.stocks) ? data.stocks : []);
        renderPagination();
        show("news-board-empty", (data.stocks || []).length === 0);
        return true;
      } catch (error) {
        if (isAbort(error) || controller.signal.aborted) return false;
        showError(error, view.loaded);
        return false;
      } finally {
        if (view.boardController === controller) show("news-board-loading", false);
      }
    }

    function sortLabel(value) {
      return value === "positive" ? "利好优先" : value === "negative" ? "利空优先" : "净分优先";
    }

    function renderBoard(stocks) {
      const list = byId("news-stock-list");
      list.replaceChildren();
      stocks.forEach((stock, index) => {
        const card = el("a", "news-stock-card");
        card.dataset.testid = "news-stock-card";
        const context = new URLSearchParams({ from_kind: view.kind, from_sort: view.sort, from_offset: String(view.offset) });
        if (view.sector) context.set("from_sector", view.sector);
        if (view.query) context.set("from_query", view.query);
        card.href = `/news/stock?code=${encodeURIComponent(stock.code)}&k=5&${context.toString()}`;
        card.dataset.code = stock.code;
        const head = el("div", "news-stock-head");
        const identity = el("div", "news-stock-identity");
        identity.append(el("span", "news-stock-rank", String(view.offset + index + 1).padStart(2, "0")));
        const name = el("span", "news-stock-nameblock");
        name.append(el("span", "news-stock-name", stock.name || "未命名股票"), el("span", "news-stock-code", stock.code || "—"));
        identity.append(name);
        const trailing = el("div", "news-stock-trailing");
        const net = el("span", `news-stock-net ${scoreClass(stock.net_score)}`);
        net.append(el("small", "", "净分"), document.createTextNode(scoreText(stock.net_score)));
        const arrow = el("span", "news-stock-arrow", "›");
        arrow.setAttribute("aria-hidden", "true");
        trailing.append(net, arrow);
        head.append(identity, trailing);
        const scores = el("div", "news-stock-scores");
        scores.append(
          el("span", "pos", `利好 ${scoreText(stock.positive_score)}`),
          el("span", "neg", `利空 ${scoreText(stock.negative_score)}`),
          el("span", "news-stock-counts", `利好 ${number(stock.positive_count)} 条 · 利空 ${number(stock.negative_count)} 条`),
          el("span", "news-stock-model", stock.llm_status === "llm" ? "LLM 归因" : stock.llm_status === "rules_budget" ? "规则结果（LLM 配额已用尽）" : "规则结果"),
        );
        const previews = el("div", "news-previews");
        previews.append(
          preview("positive", stock.preview_positive_title, stock.preview_positive_at),
          preview("negative", stock.preview_negative_title, stock.preview_negative_at),
        );
        card.append(head, scores, previews);
        list.append(card);
      });
    }

    function renderPagination() {
      const visible = view.total > view.limit;
      show("news-pagination", visible);
      const pageNumber = Math.floor(view.offset / view.limit) + 1;
      const pages = Math.max(1, Math.ceil(view.total / view.limit));
      byId("news-page-label").textContent = `第 ${pageNumber} / ${pages} 页 · 共 ${number(view.total)} 只`;
      byId("news-prev").disabled = view.offset <= 0;
      byId("news-next").disabled = view.offset + view.limit >= view.total;
    }

    async function load(refresh = false) {
      view.controller?.abort();
      view.boardController?.abort();
      const controller = new AbortController();
      view.controller = controller;
      const initial = !view.loaded;
      clearError();
      setRefreshState(refreshButton, true, "刷新资讯");
      if (initial) {
        show("news-loading", true);
        show("news-content", false);
      }
      try {
        await loadStatus(controller.signal);
        await loadSectors(controller.signal);
        if (controller.signal.aborted) return;
        show("news-loading", false);
        show("news-content", true);
        if (!await loadBoard()) return;
        view.loaded = true;
        if (refresh) notify("资讯榜单已更新");
        byId("news-live").textContent = `资讯榜单已更新，数据日期 ${view.asOf || "未知"}`;
      } catch (error) {
        if (isAbort(error) || controller.signal.aborted) return;
        show("news-loading", false);
        showError(error, view.loaded);
      } finally {
        if (view.controller === controller) {
          setRefreshState(refreshButton, false, "刷新资讯");
          show("news-loading", false);
        }
      }
    }

    kindButtons.forEach((button) => button.addEventListener("click", () => {
      const kind = button.dataset.kind;
      if (view.kind === kind) return;
      view.kind = kind;
      view.offset = 0;
      view.sector = "";
      kindButtons.forEach((item) => {
        const active = item.dataset.kind === kind;
        item.classList.toggle("is-active", active);
        item.setAttribute("aria-selected", String(active));
      });
      syncURL();
      load();
    }));
    sort.addEventListener("change", () => {
      view.sort = sort.value;
      view.offset = 0;
      syncURL();
      loadBoard();
    });
    search.addEventListener("input", () => {
      clearTimeout(timer);
      timer = setTimeout(() => {
        view.query = search.value.trim();
        view.offset = 0;
        syncURL();
        loadBoard();
      }, 300);
    });
    byId("news-prev").addEventListener("click", () => {
      view.offset = Math.max(0, view.offset - view.limit);
      syncURL();
      loadBoard();
    });
    byId("news-next").addEventListener("click", () => {
      if (view.offset + view.limit >= view.total) return;
      view.offset += view.limit;
      syncURL();
      loadBoard();
    });
    bindRefresh(byId("news-refresh"), load);
    byId("news-retry").addEventListener("click", () => load(true));
    load();
  }

  function initStock() {
    const params = new URLSearchParams(location.search);
    const code = params.get("code") || "";
    const initialK = Number.parseInt(params.get("k") || "5", 10);
    const state = { k: [3, 5, 10].includes(initialK) ? initialK : 5, detail: null, loaded: false, controller: null };
    const fromKind = params.get("from_kind") === "concept" ? "concept" : "industry";
    const fromSector = /^BK[0-9]{4}$/.test(params.get("from_sector") || "") ? params.get("from_sector") : "";
    const fromSort = ["net", "positive", "negative"].includes(params.get("from_sort")) ? params.get("from_sort") : "net";
    const fromQuery = (params.get("from_query") || "").slice(0, 40);
    const fromOffset = Math.max(0, Number.parseInt(params.get("from_offset") || "0", 10) || 0);
    const kButtons = [...document.querySelectorAll(".news-k-switch button")];
    const refreshButton = byId("stock-refresh");
    if (!/^(sh(60|68)\d{4}|sz(00|30)\d{4})$/.test(code)) {
      show("stock-loading", false);
      show("stock-error", true);
      byId("stock-error-message").textContent = "链接缺少有效的股票代码，请返回资讯榜单重新选择。";
      return;
    }
    kButtons.forEach((button) => button.classList.toggle("is-active", Number(button.dataset.k) === state.k));
    const backParams = new URLSearchParams({ kind: fromKind });
    if (fromSector) backParams.set("sector", fromSector);
    if (fromSort !== "net") backParams.set("sort", fromSort);
    if (fromQuery) backParams.set("query", fromQuery);
    if (fromOffset > 0) backParams.set("offset", String(fromOffset));
    byId("back-to-news").href = `/news?${backParams.toString()}`;

    const syncURL = () => {
      const next = new URLSearchParams({ code, k: String(state.k), from_kind: fromKind, from_sort: fromSort, from_offset: String(fromOffset) });
      if (fromSector) next.set("from_sector", fromSector);
      if (fromQuery) next.set("from_query", fromQuery);
      history.replaceState(null, "", `/news/stock?${next.toString()}`);
    };

    function showError(error, keepContent = false) {
      byId("stock-error-message").textContent = errorText(error);
      show("stock-error", true);
      if (!keepContent) show("stock-content", false);
    }

    async function load(refresh = false) {
      state.controller?.abort();
      const controller = new AbortController();
      state.controller = controller;
      const initial = !state.loaded;
      show("stock-error", false);
      setRefreshState(refreshButton, true, "刷新详情");
      if (initial) {
        show("stock-loading", true);
        show("stock-content", false);
      }
      try {
        const detail = await requestJSON(`/api/news/stock?code=${encodeURIComponent(code)}&k=${state.k}`, controller.signal);
        if (controller.signal.aborted) return;
        state.detail = detail;
        state.loaded = true;
        render(detail);
        summaryLine(detail);
        show("stock-loading", false);
        show("stock-content", true);
        byId("stock-live").textContent = `个股资讯已更新：${detail.name || code}`;
        if (refresh) notify("个股资讯已更新");
      } catch (error) {
        if (isAbort(error) || controller.signal.aborted) return;
        show("stock-loading", false);
        showError(error, state.loaded);
      } finally {
        if (state.controller === controller) {
          setRefreshState(refreshButton, false, "刷新详情");
          show("stock-loading", false);
        }
      }
    }

    function summaryLine(detail) {
      const title = byId("stock-news-title");
      title.replaceChildren(document.createTextNode(detail.name || code));
      if (detail.code) {
        title.append(document.createTextNode(" "), el("span", "stock-title-code", detail.code));
      }
      byId("stock-news-subtitle").textContent = `数据日期 ${detail.as_of || "—"} · 当前展示利好、利空各前 ${state.k} 条证据。`;
      const signalTime = detail.signal?.updated_at ? formatTime(detail.signal.updated_at) : "";
      byId("stock-status-line").textContent = signalTime && signalTime !== "—"
        ? `信号更新时间 ${signalTime} · ${modelLabel(detail.signal.llm_status)}`
        : "等待 news-sync 生成信号。";
    }

    function modelLabel(value) {
      if (value === "llm") return "LLM 归因 + 规则兜底";
      if (value === "rules_budget") return "规则结果（LLM 配额已用尽）";
      return "规则结果";
    }

    function render(detail) {
      const signal = detail.signal || {};
      byId("stock-as-of").textContent = detail.as_of || "—";
      const sectors = Array.isArray(detail.sectors) ? detail.sectors : [];
      byId("stock-sectors").textContent = sectors.length
        ? sectors.map((sector) => `${sector.name}（${sector.kind === "concept" ? "概念" : "行业"}）`).join(" · ")
        : "未归属板块";
      byId("stock-net-score").textContent = scoreText(signal.net_score);
      byId("stock-positive-score").textContent = scoreText(signal.positive_score);
      byId("stock-negative-score").textContent = scoreText(signal.negative_score);
      byId("stock-positive-count").textContent = `${number(signal.positive_count)} 条`;
      byId("stock-negative-count").textContent = `${number(signal.negative_count)} 条`;
      byId("stock-positive-summary").textContent = signal.positive_summary || "暂无模型摘要，以下按规则信号排序展示。";
      byId("stock-negative-summary").textContent = signal.negative_summary || "暂无模型摘要，以下按规则信号排序展示。";
      byId("stock-risk-notes").textContent = signal.risk_notes || "暂无额外风险提示。";
      byId("positive-total").textContent = number(detail.positive_total);
      byId("negative-total").textContent = number(detail.negative_total);
      byId("positive-k-label").textContent = String(state.k);
      byId("negative-k-label").textContent = String(state.k);
      renderArticles("positive", Array.isArray(detail.positive) ? detail.positive : []);
      renderArticles("negative", Array.isArray(detail.negative) ? detail.negative : []);
    }

    function renderArticles(polarity, articles) {
      const list = byId(`${polarity}-list`);
      list.replaceChildren();
      show(`${polarity}-empty`, articles.length === 0);
      for (const article of articles) {
        const item = el("article", `news-article ${polarity}`);
        item.dataset.testid = "news-article";
        const title = article.url ? el("a", "news-article-title", article.title || "未命名资讯") : el("span", "news-article-title", article.title || "未命名资讯");
        if (article.url) {
          title.href = article.url;
          title.target = "_blank";
          title.rel = "noopener noreferrer";
        }
        const meta = el("div", "news-article-meta");
        meta.append(
          el("span", "", article.publisher || "未知来源"),
          el("span", "", formatTime(article.published_at)),
          el("span", "news-article-id", `#${article.article_id}`),
        );
        item.append(title, meta);
        if (article.signal_summary) item.append(el("p", "news-article-summary", article.signal_summary));
        if (article.summary && article.summary !== article.signal_summary) {
          item.append(el("p", "news-article-summary secondary", article.summary));
        }
        if (!article.signal_summary && !article.summary) item.append(el("p", "news-article-summary", "暂无摘要。"));
        if (article.evidence) {
          const evidence = el("div", "news-article-evidence");
          evidence.append(el("strong", "", "证据："), document.createTextNode(article.evidence));
          item.append(evidence);
        }
        const tags = el("div", "news-article-tags");
        tags.append(
          el("span", `news-tag model`, article.model === "llm" ? "LLM" : "规则"),
          el("span", "news-tag", article.event_type || "other"),
          el("span", "news-tag", `重要度 ${number(article.materiality)}`),
          el("span", "news-tag", `置信 ${typeof article.confidence === "number" ? article.confidence.toFixed(2) : "—"}`),
          el("span", "news-tag", `信号分 ${scoreText(article.score)}`),
        );
        item.append(tags);
        list.append(item);
      }
    }

    kButtons.forEach((button) => button.addEventListener("click", () => {
      const next = Number(button.dataset.k);
      if (![3, 5, 10].includes(next) || state.k === next) return;
      state.k = next;
      kButtons.forEach((item) => item.classList.toggle("is-active", Number(item.dataset.k) === state.k));
      syncURL();
      load();
    }));
    bindRefresh(byId("stock-refresh"), load);
    byId("stock-retry").addEventListener("click", load);
    load();
  }

  if (page === "news-board") initBoard();
  else if (page === "news-stock") initStock();
})();
