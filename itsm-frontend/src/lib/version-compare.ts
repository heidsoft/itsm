/**
 * 版本号比较：分段数值感知，返回 -1 / 0 / 1。
 *
 * 版本号是后端 process_definitions.version 的原始字符串，可能是 "1.0.0"、
 * "1.10.0"、"2" 或历史遗留的纯整数。直接比较字符串会把 "1.9.0" 排在
 * "1.10.0" 之后，因此每段都尝试按整数比较，任一段不是整数时退回字典序
 * （与后端 compareVersionStrings 同一规则）。
 *
 * 仅用于「排序 / 判断谁更新」，不得用于寻址——寻址必须用原样字符串。
 */
export function compareVersionStrings(a: string, b: string): number {
  const as = String(a ?? '').split('.');
  const bs = String(b ?? '').split('.');
  const len = Math.max(as.length, bs.length);
  for (let i = 0; i < len; i += 1) {
    const av = i < as.length ? as[i] : '';
    const bv = i < bs.length ? bs[i] : '';
    const ai = Number.parseInt(av, 10);
    const bi = Number.parseInt(bv, 10);
    const aNumeric = Number.isFinite(ai) && String(ai) === av.trim();
    const bNumeric = Number.isFinite(bi) && String(bi) === bv.trim();
    if (aNumeric && bNumeric) {
      if (ai !== bi) return ai < bi ? -1 : 1;
      continue;
    }
    if (av !== bv) return av < bv ? -1 : 1;
  }
  return 0;
}
