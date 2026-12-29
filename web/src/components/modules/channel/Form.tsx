import { useState } from 'react';
import { ChevronLeft, Plus, Trash2 } from 'lucide-react';
import { useTranslations } from 'use-intl';
import {
    type ChannelDetail,
    useChannelDetail,
    useChannelStats,
    useCreateChannel,
    useUpdateChannel,
} from '@/api/channel';
import { CHANNEL_PRESETS, type ChannelPreset } from '@/lib/channel-presets';
import { useMorphingDialog } from '@/components/ui/morphing-dialog';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { FormGrants } from './FormGrants';
import { FormKeys } from './FormKeys';
import { FormPlanQuota } from './FormPlanQuota';
import { IconButton } from '@/components/common/IconButton';
import {
    emptyFormState,
    fromChannel,
    toChannelDetail,
    type ChannelFormState,
} from './state';

type StepID = 'preset' | 'connection' | 'keys' | 'grants' | 'advanced' | 'planQuota';

// ChannelForm 新建、编辑与复制共用; 编辑/复制都按 id 取回整份配置, 到齐后再进表单。
// 配置不随渠道列表下发, 故两者必然要等这一趟请求; 占位与表单同高, 弹窗不会因此跳动。
// 复制与编辑的差别只在提交侧: 预填同一份配置, 但按新建落库(id 取 0), 详见 asCopy。
export function ChannelForm({ channelId, duplicateOf, onBack }: {
    channelId?: number;
    duplicateOf?: number; // 复制来源渠道的主键; 与 channelId 互斥, 同时给出时以编辑为准。
    onBack?: () => void; // 编辑态由统计视图切入, 给出返回入口; 新建态没有可返回的视图。
}) {
    const t = useTranslations('channel.form');
    const lookupId = channelId ?? duplicateOf;
    const { data: detail, isPending, isError } = useChannelDetail(lookupId);

    if (lookupId === undefined) {
        return <ChannelFormFields />;
    }
    if (!detail) {
        return (
            <div className="flex items-center justify-center h-[min(29rem,calc(100vh-10rem))]">
                <p className="text-sm text-muted-foreground">
                    {isError ? t('detailFailed') : isPending ? t('detailLoading') : null}
                </p>
            </div>
        );
    }
    return <ChannelFormFields channel={detail} asCopy={duplicateOf !== undefined} onBack={onBack} />;
}

// ChannelFormFields 承载表单本体; 初始状态在挂载时定稿, 故必须等配置到齐后才渲染。
// 新建从模板步骤起, 编辑与复制跳过模板直接进连接步骤; 步骤顺序即数据依赖顺序:
// 模板给出地址与路径 -> 拉取需要地址与凭据 -> 授权引用凭据与模型。
// asCopy 为复制模式: 用来源渠道的配置预填, 但按新建提交。渠道名全局唯一, 副本自动加
// -copy 后缀(撞名则 -copy2 递增), 名称已可提交, 用户改不改都行; 套餐 SK 不随明文回传,
// 副本采集额度需重填, 故 plan_secret_configured 回执按未配置重置, 不沿用来源的"已存过"。
function ChannelFormFields({ channel, asCopy, onBack }: { channel?: ChannelDetail; asCopy?: boolean; onBack?: () => void }) {
    const t = useTranslations('channel.form');
    const { setIsOpen } = useMorphingDialog();
    const createChannel = useCreateChannel();
    const updateChannel = useUpdateChannel();
    // 副本取名要避开现有渠道名, 列表页的统计查询里就有全部名称, 此处复用同一缓存, 不另发请求。
    const { data: statsData } = useChannelStats();
    const [state, setState] = useState<ChannelFormState>(() => {
        if (!channel) return emptyFormState;
        const prefilled = fromChannel(channel);
        if (!asCopy) return prefilled;
        const taken = new Set((statsData ?? []).map((item) => item.channel_name));
        let name = `${channel.name}-copy`;
        for (let i = 2; taken.has(name); i += 1) name = `${channel.name}-copy${i}`;
        return { ...prefilled, name, plan_secret_configured: false };
    });
    const [step, setStep] = useState<StepID>(channel ? 'connection' : 'preset');
    const isPending = createChannel.isPending || updateChannel.isPending;
    // 新建、编辑与复制弹窗可同时存在, 控件 id 需按渠道隔离。
    const idPrefix = channel ? (asCopy ? `channel-copy-${channel.id}` : `channel-${channel.id}`) : 'new-channel';

    // 后端会拒的四项在此先挡: 名称与地址非空, 路径以 / 开头, 至少一份填了 Key 的凭据, 至少一个模型。
    const canSubmit = state.name.trim() !== ''
        && state.base_url.trim() !== ''
        && [state.openai_chat_completion_path, state.openai_response_path, state.anthropic_message_path, state.typesafe_systemone_path]
            .every((path) => path === '' || path.startsWith('/'))
        && state.keys.length > 0
        && state.keys.every((k) => k.key.trim() !== '')
        && state.models.length > 0;

    const steps: { id: StepID; label: string }[] = [
        ...(channel ? [] : [{ id: 'preset' as StepID, label: t('stepPreset') }]),
        { id: 'connection', label: t('stepConnection') },
        { id: 'keys', label: t('stepKeys') },
        { id: 'grants', label: t('stepGrants') },
        { id: 'advanced', label: t('stepAdvanced') },
        { id: 'planQuota', label: t('stepPlanQuota') },
    ];

    const applyPreset = (preset: ChannelPreset) => {
        setState({
            ...state,
            name: state.name || preset.label,
            dialect: preset.dialect,
            base_url: preset.base_url,
            openai_chat_completion_path: preset.openai_chat_completion_path,
            openai_response_path: preset.openai_response_path,
            anthropic_message_path: preset.anthropic_message_path,
        });
        setStep('connection');
    };

    // 新建、编辑与复制都一趟完成且都提交整份配置: 授权按名称引用, 与凭据和模型在同一次请求里原子生效。
    // 复制按新建提交: id 取 0 由后端分配, 不触碰来源渠道。
    const submit = (event: React.FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        if (!canSubmit) return;
        const detail = toChannelDetail(state, asCopy ? 0 : channel?.id ?? 0);
        const mutation = asCopy || !channel ? createChannel : updateChannel;
        mutation.mutate(detail, { onSuccess: () => setIsOpen(false) });
    };

    // 表单高度固定, 否则切换步骤时弹窗会随内容高度跳动; 内容更高的步骤由步骤区内部滚动消化。
    // 29rem 是连接页恰好铺满所需: 首行留白 8px + 五个字段组 290px + 五道间距 80px + 开关行 20px + 底部按钮 52px。
    // 各步骤首行统一落在同一水平线: connection 与 advanced 的首行是无边框文案, 补 8px 才能与步骤导航的按钮文案对齐;
    // keys 与 grants 的首行是 36px 控件行, 文案居中后天然齐平, 无需补白。步骤区自带 4px 内边距供焦点环显示。
    // calc 一项夹住矮屏, 弹窗不提供滚动, 内容超出视口时底部按钮会点不到。详情视图取同一高度以对齐尺寸。
    return (
        <form onSubmit={submit} className="flex flex-col md:flex-row gap-6 h-[min(29rem,calc(100vh-10rem))]">
            <nav className="md:w-28 shrink-0 flex md:flex-col gap-1 overflow-x-auto pt-1">
                {steps.map((s) => (
                    <button
                        key={s.id}
                        type="button"
                        onClick={() => setStep(s.id)}
                        className={`rounded-xl px-3 py-2 text-left text-sm font-medium whitespace-nowrap transition-colors ${step === s.id ? 'bg-muted' : 'text-muted-foreground hover:bg-muted/50'}`}
                    >
                        {s.label}
                    </button>
                ))}
                {/* 返回统计的入口与步骤同列, 顶到底部与步骤拉开距离, 表明它不是其中一步。
                    窄屏下步骤横向排布, 此时它跟在末尾, mt-auto 不生效。 */}
                {onBack && (
                    <button
                        type="button"
                        onClick={onBack}
                        className="md:mt-auto flex items-center gap-1.5 rounded-xl px-3 py-2 text-left text-sm whitespace-nowrap text-muted-foreground transition-colors hover:bg-muted/50"
                    >
                        <ChevronLeft className="size-4 shrink-0" />
                        {t('backToStats')}
                    </button>
                )}
            </nav>

            <div className="flex-1 min-w-0 flex flex-col min-h-0">
                <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain p-1">
                    {step === 'preset' && (
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                            {CHANNEL_PRESETS.map((preset) => (
                                <button
                                    key={preset.id}
                                    type="button"
                                    onClick={() => applyPreset(preset)}
                                    className="flex items-center gap-4 rounded-xl border border-border px-5 py-4 hover:bg-muted/50 transition-colors"
                                >
                                    <preset.Icon className={`size-7 shrink-0 ${preset.iconClassName ?? ''}`} />
                                    <span className="text-base font-medium truncate">{preset.label}</span>
                                </button>
                            ))}
                        </div>
                    )}

                    {step === 'connection' && (
                        <div className="space-y-4 pt-2">
                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-name`}>{t('name')}</Label>
                                <Input
                                    id={`${idPrefix}-name`}
                                    value={state.name}
                                    onChange={(e) => setState({ ...state, name: e.target.value })}
                                    className="rounded-xl"
                                    required
                                />
                            </div>
                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-base-url`}>{t('baseUrl')}</Label>
                                <Input
                                    id={`${idPrefix}-base-url`}
                                    type="url"
                                    value={state.base_url}
                                    onChange={(e) => setState({ ...state, base_url: e.target.value })}
                                    className="rounded-xl"
                                    required
                                />
                            </div>
                            {/* 上游按协议分入口时用这两项: 留空即沿用上面的默认地址, 老渠道行为不变。 */}
                            {([
                                ['openai_base_url', t('openaiBaseUrl')],
                                ['anthropic_base_url', t('anthropicBaseUrl')],
                            ] as const).map(([field, label]) => (
                                <div key={field} className="space-y-2">
                                    <Label htmlFor={`${idPrefix}-${field}`}>{label}</Label>
                                    <Input
                                        id={`${idPrefix}-${field}`}
                                        type="url"
                                        value={state[field]}
                                        onChange={(e) => setState({ ...state, [field]: e.target.value })}
                                        placeholder={t('baseUrlOverrideHint')}
                                        className="rounded-xl"
                                    />
                                </div>
                            ))}
                            {([
                                ['openai_chat_completion_path', 'OpenAI Chat'],
                                ['openai_response_path', 'OpenAI Responses'],
                                ['anthropic_message_path', 'Anthropic'],
                                ['typesafe_systemone_path', 'System One'],
                            ] as const).map(([field, label]) => (
                                <div key={field} className="space-y-2">
                                    <Label htmlFor={`${idPrefix}-${field}`}>{label}</Label>
                                    <Input
                                        id={`${idPrefix}-${field}`}
                                        value={state[field]}
                                        onChange={(e) => setState({ ...state, [field]: e.target.value })}
                                        aria-invalid={state[field] !== '' && !state[field].startsWith('/')}
                                        placeholder={field === 'typesafe_systemone_path' ? '/v1/systemone（留空即用默认）' : undefined}
                                        className="rounded-xl font-mono text-sm"
                                    />
                                </div>
                            ))}
                            <div className="flex flex-wrap items-center gap-6">
                                {([['enabled', t('enabled')], ['proxy', t('proxy')]] as const).map(([field, label]) => (
                                    <label key={field} className="flex items-center gap-2 cursor-pointer">
                                        <Switch
                                            checked={state[field]}
                                            onCheckedChange={(checked) => setState({ ...state, [field]: checked })}
                                        />
                                        <span className="text-sm">{label}</span>
                                    </label>
                                ))}
                            </div>
                        </div>
                    )}

                    {step === 'keys' && <FormKeys state={state} setState={setState} channelId={channel?.id ?? 0} />}
                    {step === 'grants' && <FormGrants state={state} setState={setState} channelId={channel?.id ?? 0} />}
                    {step === 'planQuota' && <FormPlanQuota state={state} setState={setState} idPrefix={idPrefix} />}

                    {step === 'advanced' && (
                        <div className="space-y-4 pt-2">
                            {([
                                ['channel_proxy', t('channelProxy')],
                                ['match_regex', t('matchRegex')],
                            ] as const).map(([field, label]) => (
                                <div key={field} className="space-y-2">
                                    <Label htmlFor={`${idPrefix}-${field}`}>{label}</Label>
                                    <Input
                                        id={`${idPrefix}-${field}`}
                                        value={state[field]}
                                        onChange={(e) => setState({ ...state, [field]: e.target.value })}
                                        className="rounded-xl"
                                    />
                                    {/* 匹配正则的命中语义(白名单)与全局过滤(黑名单)相反, 讲清两层叠加关系, 防止误当排除用。 */}
                                    {field === 'match_regex' && (
                                        <p className="text-xs text-muted-foreground">{t('matchRegexHint')}</p>
                                    )}
                                </div>
                            ))}
                            {/* 官方渠道: 每次探测都在动真实额度, 勾上后退出 6-12 小时的常规轮, 只参加每日夜间那一轮。 */}
                            <div className="space-y-1.5">
                                <label htmlFor={`${idPrefix}-official`} className="flex items-center gap-2 cursor-pointer">
                                    <Switch
                                        id={`${idPrefix}-official`}
                                        checked={state.official}
                                        onCheckedChange={(checked) => setState({ ...state, official: checked })}
                                    />
                                    <span className="text-sm">{t('official')}</span>
                                </label>
                                <p className="text-xs text-muted-foreground">{t('officialHint')}</p>
                            </div>
                            {/* 跳过健康检查: 面向无模型列表接口的渠道, 说明文案讲清后果再让用户勾选。 */}
                            <div className="space-y-1.5">
                                <label htmlFor={`${idPrefix}-health-check-skip`} className="flex items-center gap-2 cursor-pointer">
                                    <Switch
                                        id={`${idPrefix}-health-check-skip`}
                                        checked={state.health_check_skip}
                                        onCheckedChange={(checked) => setState({ ...state, health_check_skip: checked })}
                                    />
                                    <span className="text-sm">{t('healthCheckSkip')}</span>
                                </label>
                                <p className="text-xs text-muted-foreground">{t('healthCheckSkipHint')}</p>
                            </div>
                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-param-override`}>{t('paramOverride')}</Label>
                                <textarea
                                    id={`${idPrefix}-param-override`}
                                    value={state.param_override}
                                    onChange={(e) => setState({ ...state, param_override: e.target.value })}
                                    className="min-h-24 w-full rounded-xl border border-border bg-background px-3 py-2 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                                />
                            </div>

                            <div className="space-y-2">
                                <div className="flex items-center justify-between">
                                    <Label>{t('customHeader')}</Label>
                                    <IconButton
                                        onClick={() => setState({
                                            ...state,
                                            custom_header: [...state.custom_header, { header_key: '', header_value: '' }],
                                        })}
                                        className="size-9"
                                        tip={t('customHeaderAdd')}
                                    >
                                        <Plus className="size-4" />
                                    </IconButton>
                                </div>
                                {/* 列名只在有行时出现, 两列各占一半, 与下方输入框对齐; 末尾留出删除按钮的宽度。 */}
                                {state.custom_header.length > 0 && (
                                    <div className="flex items-center gap-2">
                                        <Label className="flex-1 text-muted-foreground">{t('customHeaderKey')}</Label>
                                        <Label className="flex-1 text-muted-foreground">{t('customHeaderValue')}</Label>
                                        <span className="size-9 shrink-0" />
                                    </div>
                                )}
                                {state.custom_header.map((header, idx) => (
                                    <div key={idx} className="flex items-center gap-2">
                                        {(['header_key', 'header_value'] as const).map((field) => (
                                            <Input
                                                key={field}
                                                value={header[field]}
                                                onChange={(e) => setState({
                                                    ...state,
                                                    custom_header: state.custom_header.map((h, i) =>
                                                        i === idx ? { ...h, [field]: e.target.value } : h),
                                                })}
                                                className="rounded-xl flex-1"
                                            />
                                        ))}
                                        <IconButton
                                            onClick={() => setState({
                                                ...state,
                                                custom_header: state.custom_header.filter((_, i) => i !== idx),
                                            })}
                                            className="size-9 hover:text-destructive"
                                            tip={t('delete')}
                                        >
                                            <Trash2 className="size-4" />
                                        </IconButton>
                                    </div>
                                ))}
                            </div>
                        </div>
                    )}
                </div>

                <div className="shrink-0 flex justify-end gap-2 pt-4">
                    <Button
                        type="button"
                        variant="secondary"
                        onClick={() => setIsOpen(false)}
                        className="rounded-xl h-9 px-4"
                    >
                        {t('cancel')}
                    </Button>
                    <Button type="submit" disabled={isPending || !canSubmit} className="rounded-xl h-9 px-4">
                        {/* 复制落库的是新渠道, 按创建措辞; 只有编辑才说保存。 */}
                        {asCopy || !channel ? t('submit') : t('save')}
                    </Button>
                </div>
            </div>
        </form>
    );
}
