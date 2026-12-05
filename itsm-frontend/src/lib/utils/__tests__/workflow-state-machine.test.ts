import {
  isValidTransition,
  getTransitionAction,
  getAllowedTransitions,
  validateTransitionOrThrow,
  isFinalStatus,
  isActiveStatus,
  isValidIncidentTransition,
  getIncidentActionVisibility,
  isValidChangeTransition,
  InvalidStateTransitionError,
} from '../workflow-state-machine';
import { TicketStatus } from '@/constants/taxonomy';

describe('isValidTransition', () => {
  it('allows NEW -> OPEN', () => {
    expect(isValidTransition(TicketStatus.NEW, TicketStatus.OPEN)).toBe(true);
  });

  it('allows NEW -> CANCELLED', () => {
    expect(isValidTransition(TicketStatus.NEW, TicketStatus.CANCELLED)).toBe(true);
  });

  it('disallows NEW -> CLOSED', () => {
    expect(isValidTransition(TicketStatus.NEW, TicketStatus.CLOSED)).toBe(false);
  });

  it('disallows CLOSED -> anything', () => {
    expect(isValidTransition(TicketStatus.CLOSED, TicketStatus.OPEN)).toBe(false);
  });

  it('allows RESOLVED -> CLOSED', () => {
    expect(isValidTransition(TicketStatus.RESOLVED, TicketStatus.CLOSED)).toBe(true);
  });

  it('allows RESOLVED -> OPEN (reopen)', () => {
    expect(isValidTransition(TicketStatus.RESOLVED, TicketStatus.OPEN)).toBe(true);
  });
});

describe('getTransitionAction', () => {
  it('returns resolveTicket for open -> resolved', () => {
    expect(getTransitionAction(TicketStatus.OPEN, TicketStatus.RESOLVED)).toBe('resolveTicket');
  });

  it('returns closeTicket for resolved -> closed', () => {
    expect(getTransitionAction(TicketStatus.RESOLVED, TicketStatus.CLOSED)).toBe('closeTicket');
  });

  it('returns null for unmapped transitions', () => {
    expect(getTransitionAction(TicketStatus.NEW, TicketStatus.OPEN)).toBeNull();
  });
});

describe('getAllowedTransitions', () => {
  it('returns array of allowed statuses from OPEN', () => {
    const allowed = getAllowedTransitions(TicketStatus.OPEN);
    expect(allowed).toContain(TicketStatus.IN_PROGRESS);
    expect(allowed).toContain(TicketStatus.RESOLVED);
  });

  it('returns empty array for CLOSED', () => {
    expect(getAllowedTransitions(TicketStatus.CLOSED)).toEqual([]);
  });
});

describe('validateTransitionOrThrow', () => {
  it('does not throw for valid transition', () => {
    expect(() => validateTransitionOrThrow(TicketStatus.NEW, TicketStatus.OPEN)).not.toThrow();
  });

  it('throws InvalidStateTransitionError for invalid', () => {
    expect(() => validateTransitionOrThrow(TicketStatus.CLOSED, TicketStatus.OPEN)).toThrow(
      InvalidStateTransitionError
    );
  });
});

describe('isFinalStatus / isActiveStatus', () => {
  it('CLOSED is final', () => {
    expect(isFinalStatus(TicketStatus.CLOSED)).toBe(true);
    expect(isActiveStatus(TicketStatus.CLOSED)).toBe(false);
  });

  it('CANCELLED is final', () => {
    expect(isFinalStatus(TicketStatus.CANCELLED)).toBe(true);
  });

  it('OPEN is active', () => {
    expect(isActiveStatus(TicketStatus.OPEN)).toBe(true);
    expect(isFinalStatus(TicketStatus.OPEN)).toBe(false);
  });
});

describe('isValidIncidentTransition', () => {
  it('allows new -> acknowledged', () => {
    expect(isValidIncidentTransition('new', 'acknowledged')).toBe(true);
  });
  it('allows new -> in_progress', () => {
    expect(isValidIncidentTransition('new', 'in_progress')).toBe(true);
  });
  it('disallows new -> investigating', () => {
    expect(isValidIncidentTransition('new', 'investigating')).toBe(false);
  });
  it('disallows closed -> new', () => {
    expect(isValidIncidentTransition('closed', 'new')).toBe(false);
  });
});

describe('isValidChangeTransition', () => {
  it('allows draft -> pending', () => {
    expect(isValidChangeTransition('draft', 'pending')).toBe(true);
  });
  it('disallows completed -> draft', () => {
    expect(isValidChangeTransition('completed', 'draft')).toBe(false);
  });
});

// 2026-12-05 事件详情实测整改（I1/I2）：
// - 新建态不得出现「解决」（后端必然拒绝的入口）
// - 已解决态不得出现「开始处理」（状态机把 resolved→in_progress 当重开语义，
//   该场景由「重新打开」承担；否则已解决事件会被静默重开且语义重复）
describe('getIncidentActionVisibility', () => {
  it('新建态：可开始处理，不可解决，不可重新打开', () => {
    expect(getIncidentActionVisibility('new')).toEqual({
      canStartProcessing: true,
      canResolve: false,
      canReopen: false,
    });
  });

  it('处理中：可解决，不可开始处理', () => {
    expect(getIncidentActionVisibility('in_progress')).toEqual({
      canStartProcessing: false,
      canResolve: true,
      canReopen: false,
    });
  });

  it('已解决：只允许重新打开，不得出现开始处理/解决', () => {
    expect(getIncidentActionVisibility('resolved')).toEqual({
      canStartProcessing: false,
      canResolve: false,
      canReopen: true,
    });
  });

  it('已关闭：只允许重新打开', () => {
    expect(getIncidentActionVisibility('closed')).toEqual({
      canStartProcessing: false,
      canResolve: false,
      canReopen: true,
    });
  });

  it('非法/未知状态：一律不可操作', () => {
    const v = getIncidentActionVisibility('unknown_status');
    expect(v.canStartProcessing).toBe(false);
    expect(v.canResolve).toBe(false);
    expect(v.canReopen).toBe(false);
  });
});
