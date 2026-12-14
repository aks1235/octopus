import { useEffect, useRef, useState } from 'react';
import { ScrollText, Trash2, HardDriveDownload, CalendarClock, FileText } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { useClearLogs } from '@/api/log';
import { useClearLogHistory } from '@/api/log-history';
import { useSettingList, useSetSetting, SettingKey } from '@/api/setting';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';

// 正文存储粒度的取值, 与服务端 model.RelayLogContentMode* 一一对应。
const CONTENT_MODES = ['delta', 'full', 'off'] as const;

// SettingLog 提供转发日志的保留策略(是否落库、保留天数)与两类清空操作:
// 清空实时流(进程内状态)与清空历史(持久化日志)是两个独立入口。
export function SettingLog() {
    const t = useTranslations('setting');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();
    const clearLogs = useClearLogs();
    const clearHistory = useClearLogHistory();

    const [keepEnabled, setKeepEnabled] = useState(true);
    const [keepPeriod, setKeepPeriod] = useState('7');
    const [contentMode, setContentMode] = useState<string>('delta');
    const initialKeepPeriod = useRef('7');

    useEffect(() => {
        if (settings) {
            const enabled = settings.find((s) => s.key === SettingKey.RelayLogKeepEnabled);
            const period = settings.find((s) => s.key === SettingKey.RelayLogKeepPeriod);
            const mode = settings.find((s) => s.key === SettingKey.RelayLogContentMode);
            if (enabled) {
                queueMicrotask(() => setKeepEnabled(enabled.value === 'true'));
            }
            if (period) {
                queueMicrotask(() => setKeepPeriod(period.value));
                initialKeepPeriod.current = period.value;
            }
            if (mode && CONTENT_MODES.includes(mode.value as (typeof CONTENT_MODES)[number])) {
                queueMicrotask(() => setContentMode(mode.value));
            }
        }
    }, [settings]);

    const handleKeepEnabledChange = (checked: boolean) => {
        setKeepEnabled(checked);
        setSetting.mutate(
            { key: SettingKey.RelayLogKeepEnabled, value: String(checked) },
            { onSuccess: () => toast.success(t('saved')) }
        );
    };

    const handleKeepPeriodSave = () => {
        const value = keepPeriod.trim();
        if (value === initialKeepPeriod.current) return;
        if (!/^\d+$/.test(value) || Number(value) < 0) {
            toast.error(t('log.keepPeriod.invalid'));
            return;
        }
        setSetting.mutate(
            { key: SettingKey.RelayLogKeepPeriod, value },
            {
                onSuccess: () => {
                    toast.success(t('saved'));
                    initialKeepPeriod.current = value;
                },
            }
        );
    };

    const handleContentModeChange = (value: string) => {
        setContentMode(value);
        setSetting.mutate(
            { key: SettingKey.RelayLogContentMode, value },
            { onSuccess: () => toast.success(t('saved')) }
        );
    };

    const handleClearLogs = () => {
        clearLogs.mutate(undefined, {
            onSuccess: () => toast.success(t('log.clearSuccess')),
            onError: () => toast.error(t('log.clearFailed')),
        });
    };

    const handleClearHistory = () => {
        clearHistory.mutate(undefined, {
            onSuccess: () => toast.success(t('log.clearHistorySuccess')),
            onError: () => toast.error(t('log.clearHistoryFailed')),
        });
    };

    return (
        <div className="space-y-5 rounded-3xl border border-border bg-card p-6">
            <h2 className="flex items-center gap-2 text-lg font-bold text-card-foreground">
                <ScrollText className="size-5" />
                {t('log.title')}
            </h2>

            {/* 保留策略 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <HardDriveDownload className="size-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('log.keep.label')}</span>
                </div>
                <Switch
                    checked={keepEnabled}
                    onCheckedChange={handleKeepEnabledChange}
                    disabled={setSetting.isPending}
                />
            </div>
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <CalendarClock className="size-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('log.keepPeriod.label')}</span>
                </div>
                <Input
                    className="h-9 w-28 rounded-xl text-right"
                    value={keepPeriod}
                    onChange={(e) => setKeepPeriod(e.target.value)}
                    onBlur={handleKeepPeriodSave}
                    disabled={!keepEnabled || setSetting.isPending}
                    placeholder={t('log.keepPeriod.placeholder')}
                />
            </div>

            {/* 正文存储粒度: 与保留期正交, 决定"每条日志存多少正文" */}
            <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-4">
                    <div className="flex items-center gap-3">
                        <FileText className="size-5 text-muted-foreground" />
                        <span className="text-sm font-medium">{t('log.contentMode.label')}</span>
                    </div>
                    <Select value={contentMode} onValueChange={handleContentModeChange} disabled={setSetting.isPending}>
                        <SelectTrigger className="h-9 w-36 rounded-xl">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent className="rounded-xl">
                            <SelectItem value="delta" className="rounded-xl">{t('log.contentMode.delta')}</SelectItem>
                            <SelectItem value="full" className="rounded-xl">{t('log.contentMode.full')}</SelectItem>
                            <SelectItem value="off" className="rounded-xl">{t('log.contentMode.off')}</SelectItem>
                        </SelectContent>
                    </Select>
                </div>
                <p className="pl-8 text-xs text-muted-foreground">{t('log.contentMode.hint')}</p>
            </div>

            {/* 清空实时流(进程内状态) */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Trash2 className="size-5 text-muted-foreground" />
                    <span className="text-sm font-medium">{t('log.clearLive.label')}</span>
                </div>
                <Button
                    variant="outline"
                    size="sm"
                    onClick={handleClearLogs}
                    disabled={clearLogs.isPending}
                    className="rounded-xl"
                >
                    {clearLogs.isPending ? t('log.clear.clearing') : t('log.clearLive.button')}
                </Button>
            </div>

            {/* 清空历史(持久化日志, 含迁移数据, 不可恢复) */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Trash2 className="size-5 text-destructive/70" />
                    <span className="text-sm font-medium">{t('log.clear.label')}</span>
                </div>
                <Button
                    variant="destructive"
                    size="sm"
                    onClick={handleClearHistory}
                    disabled={clearHistory.isPending}
                    className="rounded-xl"
                >
                    {clearHistory.isPending ? t('log.clear.clearing') : t('log.clear.button')}
                </Button>
            </div>
        </div>
    );
}
