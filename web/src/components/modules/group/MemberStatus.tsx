import { useEffect, useState } from 'react';
import { useDeadlineClock } from './useDeadlineClock';
import { CircleCheck } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { Badge } from '@/components/ui/badge';
import { cn } from '@/lib/utils';
import type { Group } from '@/api/group';

// MemberStatusProps 描述成员的冷却和亲和状态。
interface MemberStatusProps {
    group: Group; // group 提供当前路由和成员冷却时间戳。
    itemId?: number; // itemId 是待展示状态的成员 ID。
    // now 可选: 传了就用外部时钟(日志详情这类本来就有共享时钟的地方), 不传则按自己的
    // deadline 起一个定时器。后者是常态 —— 让每个徽标只在自己倒计时时刷新,
    // 而不是把整张分组卡每秒重渲染一遍。
    now?: number;
    active?: boolean; // active 表示该成员当前正在使用。
    activeClassName?: string; // activeClassName 调整原有选中图标在不同列表中的间距。
}

// useRuntimeClock 为一个或多个分组提供共享倒计时当前时间。
export function useRuntimeClock(source?: Group | Group[]) {
    const [now, setNow] = useState(() => Date.now());
    const groups = source === undefined ? [] : Array.isArray(source) ? source : [source];
    let enabled = false;
    let lastDeadline = 0;
    for (const group of groups) {
        // 手动模式没有进程内路由, 冷却与亲和都不适用; 故障转移与轮询的冷却都要参与计时。
        if (group.mode === 'manual') continue;
        enabled = true;
        // 亲和只存在于故障转移: 轮询按计数器旋转, 不参与亲和。
        if (group.mode === 'failover') {
            lastDeadline = Math.max(lastDeadline, group.runtime.affinity_until);
        }
        for (const cooldownUntil of Object.values(group.runtime.cooldowns)) {
            lastDeadline = Math.max(lastDeadline, cooldownUntil);
        }
    }

    useEffect(() => {
        if (!enabled) return;

        let timer = 0;
        const tick = () => {
            const next = Date.now();
            setNow(next);
            if (next >= lastDeadline) window.clearInterval(timer);
        };
        // 依赖变化后先异步校正一次，避免上一轮倒计时结束后残留的旧时间参与判断。
        const immediate = window.setTimeout(tick, 0);
        if (Date.now() < lastDeadline) timer = window.setInterval(tick, 1000);

        return () => {
            window.clearTimeout(immediate);
            window.clearInterval(timer);
        };
    }, [enabled, lastDeadline]);

    return now;
}

// MemberStatus 展示成员的冷却、亲和倒计时或当前使用圆点。
export function MemberStatus({ group, itemId, now, active = false, activeClassName }: MemberStatusProps) {
    const t = useTranslations('group.card');

    // 故障转移与轮询都有冷却徽标; 亲和倒计时仅故障转移参与, 轮询即便状态里残留也不展示。
    const cooldownUntil = group.mode !== 'manual' && itemId !== undefined
        ? (group.runtime.cooldowns[itemId] ?? 0)
        : 0;
    const affinityUntil = group.mode === 'failover' && itemId !== undefined && group.runtime.current_item_id === itemId
        ? group.runtime.affinity_until
        : 0;
    const deadline = Math.max(cooldownUntil, affinityUntil);
    // 外部没给时钟时才自己起定时器; 无冷却/亲和(deadline 为 0)时函数体内不会创建 interval。
    const internalNow = useDeadlineClock(now === undefined ? deadline : 0);
    const current = now ?? internalNow;

    if (current < cooldownUntil || current < affinityUntil) {
        const cooling = current < cooldownUntil;
        const target = cooling ? cooldownUntil : affinityUntil;
        const label = t(cooling ? 'cooling' : 'affinity', { seconds: Math.ceil((target - current) / 1000) });

        return (
            <Badge
                variant="outline"
                className={cn(
                    'shrink-0 px-1.5 py-0 text-[10px] font-medium',
                    cooling
                        ? 'border-orange-500/30 bg-orange-500/10 text-orange-600 dark:text-orange-400'
                        : 'border-cyan-500/30 bg-cyan-500/10 text-cyan-600 dark:text-cyan-400'
                )}
            >
                {label}
            </Badge>
        );
    }

    return active ? (
        <span aria-hidden="true" className={cn('inline-flex shrink-0 text-primary', activeClassName)}>
            <CircleCheck className="size-4" />
        </span>
    ) : null;
}
