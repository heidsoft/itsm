(() => {
  const id = 'cm-modal-fix-verification';
  document.getElementById(id)?.remove();
  const s = document.createElement('style');
  s.id = id;
  s.textContent = `
    html .ant-modal { max-height: calc(100vh - 128px); max-height: calc(100dvh - 128px); }
    html .ant-modal-container { display:flex; flex-direction:column; max-height:calc(100vh - 128px); max-height:calc(100dvh - 128px); }
    html .ant-modal-header, html .ant-modal-footer { flex:0 0 auto; }
    html .ant-modal-body { flex:1 1 auto; min-height:0; overflow-y:auto; overscroll-behavior:contain; }
    @media (max-height:640px) {
      html .ant-modal { top:16px; max-height:calc(100vh - 32px); max-height:calc(100dvh - 32px); }
      html .ant-modal-container { max-height:calc(100vh - 32px); max-height:calc(100dvh - 32px); }
    }
  `;
  document.head.appendChild(s);
  return { injected: true, rules: s.sheet.cssRules.length };
})()
