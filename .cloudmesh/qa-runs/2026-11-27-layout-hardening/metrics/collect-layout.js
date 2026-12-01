(() => {
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const de = document.documentElement;
  const stats = {
    path: location.pathname,
    viewport: [vw, vh],
    document: { scrollWidth: de.scrollWidth, clientWidth: de.clientWidth, horizontalOverflow: de.scrollWidth > de.clientWidth + 1 },
    cards: [...document.querySelectorAll('.ant-card')].slice(0, 8).map((c) => {
      const r = c.getBoundingClientRect();
      return { x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height) };
    }),
    breakWordElements: [...document.querySelectorAll('.ant-typography, .ant-typography strong, code')].filter((el) => getComputedStyle(el).wordBreak === 'break-word' && el.scrollHeight > 24).slice(0, 6).map((el) => ({
      tag: el.tagName,
      text: (el.textContent || '').trim().slice(0, 40),
      w: Math.round(el.getBoundingClientRect().width),
      h: Math.round(el.getBoundingClientRect().height)
    })),
    modals: [...document.querySelectorAll('.ant-modal')].map((m) => {
      const r = m.getBoundingClientRect();
      const b = m.querySelector('.ant-modal-body');
      const f = m.querySelector('.ant-modal-footer');
      const br = b?.getBoundingClientRect();
      const fr = f?.getBoundingClientRect();
      return {
        title: m.querySelector('.ant-modal-title')?.textContent || '',
        rect: [Math.round(r.x), Math.round(r.y), Math.round(r.width), Math.round(r.height)],
        bottomOverflow: Math.round(r.bottom - vh),
        bodyOverflowY: b ? getComputedStyle(b).overflowY : null,
        bodyScrollable: b ? b.scrollHeight > b.clientHeight + 1 : false,
        footerBottom: fr ? Math.round(fr.bottom) : null,
        footerVisible: fr ? fr.bottom <= vh + 1 : false
      };
    })
  };
  return stats;
})()
