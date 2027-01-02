import {
  buildCatalogFormRules,
  extractCustomFormData,
  parseCatalogFormSchema,
  serializeCatalogFormSchema,
} from '../form-schema';

const vpnSchema = {
  version: 1,
  fields: [
    { key: 'vpnAccount', label: 'VPN 账号', type: 'text', required: true, maxLength: 50 },
    { key: 'accessScope', label: '访问网段', type: 'select', required: true, options: ['研发网', '测试网'] },
    { key: 'durationDays', label: '申请时长（天）', type: 'number', required: true, min: 1, max: 90 },
    { key: 'effectiveDate', label: '生效日期', type: 'date' },
    { key: 'reasonDetail', label: '访问用途说明', type: 'textarea', required: true, maxLength: 500 },
  ],
};

describe('catalog form schema utilities', () => {
  it('treats empty / legacy schema as compatible with no custom fields', () => {
    expect(parseCatalogFormSchema(null)).toEqual({ schema: null, errors: [] });
    expect(parseCatalogFormSchema({})).toEqual({ schema: null, errors: [] });
    expect(extractCustomFormData({ title: 'legacy' }, null)).toEqual({});
    expect(serializeCatalogFormSchema([])).toEqual({});
  });

  it('parses all supported field types and serializes back without loss', () => {
    const parsed = parseCatalogFormSchema(vpnSchema);
    expect(parsed.errors).toEqual([]);
    expect(parsed.schema?.version).toBe(1);
    expect(parsed.schema?.fields.map(f => f.type)).toEqual(['text', 'select', 'number', 'date', 'textarea']);
    expect(serializeCatalogFormSchema(parsed.schema!.fields)).toEqual(vpnSchema);
  });

  it('rejects unsupported versions, reserved compliance keys, duplicate keys and invalid options', () => {
    expect(parseCatalogFormSchema({ version: 99, fields: [] }).errors.join()).toContain('不支持的表单 schema 版本');
    expect(parseCatalogFormSchema({ fields: [{ key: 'title', label: '标题', type: 'text' }] }).errors.join())
      .toContain('通用合规字段保留');
    // priority 是审批求值上下文的内置字段（QA-0499 / QA-0507）：申请表单内置
    // 「优先级」选择器，自定义表单复用同名 key 会让两个 Form.Item 注册同一个
    // 表单值 —— 目录自定义值覆盖用户选择的优先级，审批条件按错误优先级求值。
    expect(parseCatalogFormSchema({ fields: [{ key: 'priority', label: '紧急程度', type: 'text' }] }).errors.join())
      .toContain('通用合规字段保留');
    expect(parseCatalogFormSchema({
      fields: [
        { key: 'dup', label: '一', type: 'text' },
        { key: 'dup', label: '二', type: 'text' },
      ],
    }).errors.join()).toContain('重复');
    expect(parseCatalogFormSchema({
      fields: [{ key: 'scope', label: '网段', type: 'select', options: [] }],
    }).errors.join()).toContain('options');
    expect(parseCatalogFormSchema({
      fields: [{ key: 'days', label: '天数', type: 'number', min: 10, max: 1 }],
    }).errors.join()).toContain('min 不能大于 max');
  });

  it('builds antd rules matching backend validation', () => {
    const parsed = parseCatalogFormSchema(vpnSchema);
    const rules = buildCatalogFormRules(parsed.schema!.fields[0]);
    expect(rules.some(r => typeof r === 'object' && 'required' in r && r.required === true)).toBe(true);
    expect(rules.some(r => typeof r === 'object' && 'max' in r && r.max === 50)).toBe(true);
    const numberRules = buildCatalogFormRules(parsed.schema!.fields[2]);
    expect(numberRules.some(r => typeof r === 'object' && 'min' in r && r.min === 1)).toBe(true);
    expect(numberRules.some(r => typeof r === 'object' && 'max' in r && r.max === 90)).toBe(true);
  });

  it('extracts only schema-declared keys and formats dates as YYYY-MM-DD', () => {
    const parsed = parseCatalogFormSchema(vpnSchema);
    const dayjsLike = { format: (fmt: string) => (fmt === 'YYYY-MM-DD' ? '2026-12-30' : '') };
    expect(extractCustomFormData({
      title: 'must not leak',
      vpnAccount: 'zhangsan',
      accessScope: '研发网',
      durationDays: '30',
      effectiveDate: dayjsLike,
      reasonDetail: '远程研发',
      unknownKey: 'ignored',
    }, parsed.schema)).toEqual({
      vpnAccount: 'zhangsan',
      accessScope: '研发网',
      durationDays: 30,
      effectiveDate: '2026-12-30',
      reasonDetail: '远程研发',
    });
  });
});
