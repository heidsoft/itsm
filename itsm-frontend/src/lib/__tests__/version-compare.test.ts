import { compareVersionStrings } from '../version-compare';

describe('compareVersionStrings', () => {
  it('按分段数值比较，不按字典序', () => {
    // 字典序会把 "1.9.0" 排在 "1.10.0" 之后
    expect(compareVersionStrings('1.10.0', '1.9.0')).toBeGreaterThan(0);
    expect(compareVersionStrings('1.9.0', '1.10.0')).toBeLessThan(0);
    expect(compareVersionStrings('10', '9')).toBeGreaterThan(0);
  });

  it('相同版本返回 0', () => {
    expect(compareVersionStrings('1.0.0', '1.0.0')).toBe(0);
    expect(compareVersionStrings('2', '2')).toBe(0);
  });

  it('段数不齐时缺段按空串处理，短版本更旧', () => {
    expect(compareVersionStrings('1.0.0', '1.0')).toBeGreaterThan(0);
    expect(compareVersionStrings('1', '1.0.0')).toBeLessThan(0);
  });

  it('非数字段退回字典序，不抛异常', () => {
    expect(compareVersionStrings('1.0.0-beta', '1.0.0-alpha')).toBeGreaterThan(0);
    expect(compareVersionStrings('', '1')).toBeLessThan(0);
  });

  it('前导零不按数值吞掉，保持可预测顺序', () => {
    expect(compareVersionStrings('01', '1')).not.toBe(0);
  });
});
