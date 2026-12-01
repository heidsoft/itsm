(() => {
  const result = {
    viewport: [window.innerWidth, window.innerHeight],
    doc: {
      scrollWidth: document.documentElement.scrollWidth,
      clientWidth: document.documentElement.clientWidth,
    },
    label: null,
    toolbar: null,
    table: null,
  };

  const label = document.querySelector('span.field-label, strong');
  const roleLabel = [...document.querySelectorAll('strong')].find(
    (el) => el.textContent?.trim() === '选择角色：',
  );
  const measuredLabel = roleLabel?.parentElement ?? label;
  if (measuredLabel && (measuredLabel.textContent || '').includes('选择角色')) {
    const rect = measuredLabel.getBoundingClientRect();
    const style = getComputedStyle(measuredLabel);
    const card = measuredLabel.closest('.ant-card');
    const row = measuredLabel.closest('.ant-row');
    result.label = {
      width: Math.round(rect.width),
      height: Math.round(rect.height),
      whiteSpace: style.whiteSpace,
      wordBreak: style.wordBreak,
    };
    result.toolbar = {
      cardClientWidth: card?.clientWidth ?? null,
      cardScrollWidth: card?.scrollWidth ?? null,
      rowClientWidth: row?.clientWidth ?? null,
      rowScrollWidth: row?.scrollWidth ?? null,
      actionColumnScrollWidth: row?.lastElementChild?.scrollWidth ?? null,
      actionColumnClientWidth: row?.lastElementChild?.clientWidth ?? null,
    };
  }

  const header = [...document.querySelectorAll('.ant-table-thead th')].find(
    (th) => th.textContent?.trim() === '能力',
  );
  const token = document.querySelector('.code-token');
  const scroller = document.querySelector('.ant-table-content');
  if (header || scroller) {
    const table = document.querySelector('table');
    result.table = {
      keyColumnWidth: Math.round(header?.getBoundingClientRect().width ?? 0),
      tableWidth: table ? Math.round(table.getBoundingClientRect().width) : null,
      tokenWidth: token ? Math.round(token.getBoundingClientRect().width) : null,
      tokenHeight: token ? Math.round(token.getBoundingClientRect().height) : null,
      tokenWhiteSpace: token ? getComputedStyle(token).whiteSpace : null,
      scrollerClientWidth: scroller?.clientWidth ?? null,
      scrollerScrollWidth: scroller?.scrollWidth ?? null,
      scrollerOverflowX: scroller ? getComputedStyle(scroller).overflowX : null,
      scrollerRight: scroller ? Math.round(scroller.getBoundingClientRect().right) : null,
    };
  }

  return result;
})()
