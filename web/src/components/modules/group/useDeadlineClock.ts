import { useEffect, useState } from 'react';

// useDeadlineClock 只在 deadline 未到时每秒推进一次, 到点自动停。
// deadline 为 0 或已过期时完全不启动定时器。
//
// 单独成文件: react-refresh 要求组件文件只导出组件, 而两个组件
// (成员徽标与分组卡的冷却按钮)都要用它。
export function useDeadlineClock(deadline: number): number {
    const [now, setNow] = useState(() => Date.now());

    useEffect(() => {
        if (deadline <= Date.now()) return;

        const timer = window.setInterval(() => {
            const next = Date.now();
            setNow(next);
            if (next >= deadline) window.clearInterval(timer);
        }, 1000);
        return () => window.clearInterval(timer);
    }, [deadline]);

    return now;
}
