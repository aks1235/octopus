import { useCallback, useMemo, useState, type FormEvent } from 'react';
import { Check, ChevronDownIcon, HelpCircle, Plus, Search, Sparkles, Trash2 } from 'lucide-react';
import { useTranslations } from 'use-intl';
import * as AccordionPrimitive from '@radix-ui/react-accordion';
import { Protocol, useChannelGrantList } from '@/api/channel';
import { Button } from '@/components/ui/button';
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { Accordion, AccordionContent, AccordionItem } from '@/components/ui/accordion';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';
import { getModelIcon } from '@/lib/model-icons';
import { compileMemberRegex } from '@/lib/member-regex';
import { ProbeHistoryPanel } from './ProbeHistoryPanel';
import { ProbeHistoryDialog } from './ProbeHistoryDialog';
import type { GroupMode, GroupRelayConfig } from '@/api/group';
import type { SelectedMember } from './ItemList';
import { MemberList } from './ItemList';
import { channelOrderOf, matchesGroupName, memberKey, normalizeKey } from './utils';

export type GroupEditorValues = {
    name: string;
    mode: GroupMode;
    relay_config: GroupRelayConfig;
    member_regex: string;
    context_length: number;
    members: SelectedMember[];
    channelOrder?: number[]; // 正则分组编辑后的渠道顺序（去重、按首次出现序）；仅当与初始顺序不同时给出，由提交方先走顺序端点。
};

// DEFAULT_CONTEXT_LENGTH 与后端 DefaultGroupContextLength 保持一致:
// 新建分组时表单预填这个值, 用户可改成真实上限。
const DEFAULT_CONTEXT_LENGTH = 1000000;

// defaultRelayConfig 提供创建分组时的前端初始配置。
const defaultRelayConfig: GroupRelayConfig = {
    member_max_attempts: 2,
    member_retry_interval_seconds: 1,
    member_non_stream_response_timeout_seconds: 120,
    member_stream_first_event_timeout_seconds: 30,
    member_cooldown_seconds: 60,
    member_max_cooldown_seconds: 600,
    member_affinity_seconds: 0,
};

// arraysEqual 判断两个数字数组按元素相等, 供渠道顺序的变更检测。
function arraysEqual(a: number[], b: number[]) {
    return a.length === b.length && a.every((value, index) => value === b[index]);
}

// PROTOCOL_TAGS 是凭据行上的协议标识。
// 此处写全称: 凭据行只有名称一列, 横向有余量; 渠道表单的授权矩阵是三列复选框, 列宽紧张才用缩写。
const PROTOCOL_TAGS = [
    { bit: Protocol.OpenAIChatCompletion, label: 'Chat' },
    { bit: Protocol.OpenAIResponse, label: 'Response' },
    { bit: Protocol.AnthropicMessage, label: 'Message' },
    { bit: Protocol.TypeSafeSystemOne, label: 'SystemOne' },
];

// FieldHelp 渲染配置字段的简短帮助提示。
function FieldHelp({ text }: { text: string }) {
    return (
        <Tooltip>
            <TooltipTrigger asChild>
                <HelpCircle className="size-4 cursor-help text-muted-foreground" />
            </TooltipTrigger>
            <TooltipContent side="top" sideOffset={10} align="center">
                {text}
            </TooltipContent>
        </Tooltip>
    );
}

function ModelPickerSection({
    grantMembers,
    selectedMembers,
    onAdd,
    onAutoAdd,
    autoAddDisabled,
}: {
    grantMembers: SelectedMember[];
    selectedMembers: SelectedMember[];
    onAdd: (channel: SelectedMember) => void;
    onAutoAdd: () => void;
    autoAddDisabled: boolean;
}) {
    const t = useTranslations('group');
    const [searchKeyword, setSearchKeyword] = useState('');

    const selectedKeys = useMemo(() => new Set(selectedMembers.map(memberKey)), [selectedMembers]);
    const normalizedSearch = searchKeyword.trim().toLowerCase();

    // 候选按渠道 -> 模型 -> 凭据三级组织: 一个模型可有多份凭据, 各自是独立授权, 需再展开一级才能分别选取。
    // 三级顺序沿用后端给出的候选顺序: Map 保留插入顺序, 后端已按渠道, 模型, 凭据排好, 此处无需再排。
    const channels = useMemo(() => {
        const byChannel = new Map<number, {
            id: number;
            name: string;
            models: Map<string, SelectedMember[]>;
        }>();
        grantMembers.forEach((mc) => {
            let channel = byChannel.get(mc.channel_id);
            if (!channel) {
                channel = { id: mc.channel_id, name: mc.channel_name, models: new Map() };
                byChannel.set(mc.channel_id, channel);
            }
            const grants = channel.models.get(mc.name);
            if (grants) grants.push(mc);
            else channel.models.set(mc.name, [mc]);
        });

        return Array.from(byChannel.values()).map((channel) => ({
            id: channel.id,
            name: channel.name,
            models: Array.from(channel.models, ([name, grants]) => ({ name, grants })),
        }));
    }, [grantMembers]);

    const filteredChannels = useMemo(() => {
        if (!normalizedSearch) return channels;
        return channels.reduce<typeof channels>((acc, channel) => {
            if (channel.name.toLowerCase().includes(normalizedSearch)) {
                acc.push(channel);
                return acc;
            }

            const models = channel.models.filter((model) => model.name.toLowerCase().includes(normalizedSearch));
            if (models.length > 0) acc.push({ ...channel, models });
            return acc;
        }, []);
    }, [channels, normalizedSearch]);

    return (
        <div className="rounded-xl border border-border/50 bg-muted/30 flex flex-col min-h-0">
            <div className="grid grid-cols-[1fr_auto_1fr] items-center gap-2 px-3 py-2 border-b border-border/30 bg-muted/50">
                <span className="min-w-0 justify-self-start text-sm font-medium text-foreground">
                    {t('form.addItem')}
                </span>

                <div className="relative justify-self-center w-30">
                    <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                    <Input
                        value={searchKeyword}
                        onChange={(event) => setSearchKeyword(event.target.value)}
                        className="h-6 rounded-lg border-border/60 bg-background/70 pl-7 pr-2 text-xs shadow-none focus-visible:border-border/60 focus-visible:ring-0"
                        aria-label="search"
                    />
                </div>

                <button
                    type="button"
                    onClick={onAutoAdd}
                    className={cn(
                        'justify-self-end shrink-0 flex items-center gap-1 px-2 py-1 rounded-lg text-xs font-medium transition-colors',
                        autoAddDisabled
                            ? 'text-muted-foreground/50 cursor-not-allowed'
                            : 'hover:bg-muted text-muted-foreground hover:text-foreground'
                    )}
                    disabled={autoAddDisabled}
                >
                    <Sparkles className="size-3.5" />
                    <span>{t('form.autoAdd')}</span>
                </button>
            </div>

            <div className="flex-1 min-h-0 overflow-y-auto p-2">
                <Accordion type="multiple" className="w-full space-y-2">
                    {filteredChannels.map((channel) => {
                        // 计数按授权算而非按模型: 展开后每份凭据都是一个可选项。
                        const grants = channel.models.flatMap((model) => model.grants);
                        const total = grants.length;
                        const selectedCount = grants.reduce(
                            (acc, m) => acc + (selectedKeys.has(memberKey(m)) ? 1 : 0),
                            0
                        );
                        const available = total - selectedCount;

                        return (
                            <AccordionItem key={channel.id} value={`channel-${channel.id}`}>
                                <AccordionPrimitive.Header className="rounded-lg bg-muted sticky top-0 z-10 flex px-2 overflow-hidden">
                                    <AccordionPrimitive.Trigger className="flex flex-1 min-w-0 items-center gap-4 py-4 text-left text-sm transition-all outline-none focus-visible:ring-[3px] disabled:pointer-events-none disabled:opacity-50 [&[data-state=open]>svg]:rotate-180">
                                        <span className="truncate">{channel.name}</span>
                                        <span className="text-xs text-muted-foreground shrink-0">
                                            {available}/{total}
                                        </span>
                                        <ChevronDownIcon className="text-muted-foreground pointer-events-none size-4 shrink-0 transition-transform duration-200" />
                                    </AccordionPrimitive.Trigger>
                                </AccordionPrimitive.Header>
                                <AccordionContent className="px-2 pt-2">
                                    <div className="flex flex-col gap-1.5">
                                        {channel.models.map((model) => {
                                            const { Icon, className: iconClassName } = getModelIcon(model.name);
                                            const modelSelected = model.grants.reduce(
                                                (acc, m) => acc + (selectedKeys.has(memberKey(m)) ? 1 : 0),
                                                0
                                            );
                                            return (
                                                <div key={model.name} className="rounded-lg border border-border/50 bg-background">
                                                    {/* 模型行只作分组标题, 不可点选: 可选的是它下面的凭据, 一份凭据一条授权。 */}
                                                    <div className="flex items-center justify-between gap-2 px-2.5 py-2">
                                                        <span className="flex items-center gap-2 min-w-0">
                                                            <Icon aria-hidden="true" className={iconClassName} width={16} height={16} />
                                                            <span className="text-sm font-medium truncate">{model.name}</span>
                                                        </span>
                                                        <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
                                                            {model.grants.length - modelSelected}/{model.grants.length}
                                                        </span>
                                                    </div>

                                                    <div className="flex flex-col border-t border-border/50">
                                                        {model.grants.map((m) => {
                                                            const isSelected = selectedKeys.has(memberKey(m));
                                                            return (
                                                                <button
                                                                    key={memberKey(m)}
                                                                    type="button"
                                                                    onClick={() => !isSelected && onAdd(m)}
                                                                    disabled={isSelected}
                                                                    className={cn(
                                                                        'flex w-full items-center justify-between gap-2 px-2.5 py-1.5 pl-8 text-left transition-colors',
                                                                        isSelected ? 'opacity-60 cursor-not-allowed' : 'hover:bg-muted'
                                                                    )}
                                                                >
                                                                    <span className="flex min-w-0 items-center gap-2">
                                                                        <span className="truncate text-xs text-muted-foreground">{m.key_name}</span>
                                                                        {/* 渠道或凭据已禁用的候选仍然可选(添加入口本身合法), 但要一眼看出它当前转不出去。 */}
                                                                        {!m.enabled && (
                                                                            <span className="shrink-0 rounded border border-border/60 px-1 text-[10px] leading-4 text-muted-foreground/70">
                                                                                {t('form.unavailableTag')}
                                                                            </span>
                                                                        )}
                                                                        {/* 标出该凭据讲得通的协议: 同一模型的不同凭据可能只支持其中一部分, 选之前就要能看出来。 */}
                                                                        {PROTOCOL_TAGS.map(({ bit, label }) => (m.protocols & bit) !== 0 && (
                                                                            <span
                                                                                key={bit}
                                                                                className="shrink-0 rounded border border-border/60 px-1 text-[10px] leading-4 text-muted-foreground"
                                                                            >
                                                                                {label}
                                                                            </span>
                                                                        ))}
                                                                    </span>
                                                                    <span className="shrink-0 text-muted-foreground">
                                                                        {isSelected ? (
                                                                            <Check className="size-4 text-primary" />
                                                                        ) : (
                                                                            <Plus className="size-4" />
                                                                        )}
                                                                    </span>
                                                                </button>
                                                            );
                                                        })}
                                                    </div>
                                                </div>
                                            );
                                        })}
                                    </div>
                                </AccordionContent>
                            </AccordionItem>
                        );
                    })}
                </Accordion>
            </div>
        </div>
    );
}

function SortSection({
    members,
    onReorder,
    onRemove,
    removingIds,
    onClear,
}: {
    members: SelectedMember[];
    onReorder: (members: SelectedMember[]) => void;
    onRemove: (id: string) => void;
    removingIds: Set<string>;
    onClear: () => void;
}) {
    const t = useTranslations('group');

    return (
        <div className="rounded-xl border border-border/50 bg-muted/30 flex flex-col min-h-0">
            <div className="flex items-center justify-between px-3 py-2 border-b border-border/30 bg-muted/50">
                <span className="text-sm font-medium text-foreground">
                    {t('form.items')}
                    {members.length > 0 && (
                        <span className="ml-1.5 text-xs text-muted-foreground font-normal">
                            ({members.length})
                        </span>
                    )}
                </span>
                <button
                    type="button"
                    onClick={onClear}
                    disabled={members.length === 0}
                    className={cn(
                        'flex items-center gap-1 px-2 py-1 rounded-lg text-xs font-medium transition-colors',
                        members.length === 0
                            ? 'text-muted-foreground/50 cursor-not-allowed'
                            : 'hover:bg-muted text-muted-foreground hover:text-foreground'
                    )}
                >
                    <Trash2 className="size-3.5" />
                    <span>{t('form.clear')}</span>
                </button>
            </div>

            <div className="flex-1 min-h-0">
                <MemberList
                    members={members}
                    onReorder={onReorder}
                    onRemove={onRemove}
                    removingIds={removingIds}
                    showConfirmDelete={false}
                />
            </div>
        </div>
    );
}

// RegexMemberSection 是正则分组的成员区: 可拖拽排序的成员列表 + 正则说明 + 一键吸纳(按正则立即预览吸纳结果)。
// 成员集合只读(不挂 onRemove, 由正则重算定稿), 顺序可编辑: 拖拽暂存到编辑态, 随表单一并保存;
// 吸纳只是编辑态预览: 保存后后端按同一正则重算, 与预览保持一致。
function RegexMemberSection({
    members,
    matchCount,
    showMatchCount,
    onReorder,
    onAbsorb,
    absorbDisabled,
}: {
    members: SelectedMember[];
    matchCount: number;
    showMatchCount: boolean;
    onReorder: (members: SelectedMember[]) => void;
    onAbsorb: () => void;
    absorbDisabled: boolean;
}) {
    const t = useTranslations('group');

    return (
        <div className="rounded-xl border border-border/50 bg-muted/30 flex flex-col min-h-0">
            <div className="flex items-center justify-between gap-2 px-3 py-2 border-b border-border/30 bg-muted/50">
                <span className="min-w-0 text-sm font-medium text-foreground">
                    {t('form.items')}
                    {members.length > 0 && (
                        <span className="ml-1.5 text-xs text-muted-foreground font-normal">({members.length})</span>
                    )}
                </span>

                <button
                    type="button"
                    onClick={onAbsorb}
                    disabled={absorbDisabled}
                    className={cn(
                        'justify-end shrink-0 flex items-center gap-1 px-2 py-1 rounded-lg text-xs font-medium transition-colors',
                        absorbDisabled
                            ? 'text-muted-foreground/50 cursor-not-allowed'
                            : 'hover:bg-muted text-muted-foreground hover:text-foreground'
                    )}
                >
                    <Sparkles className="size-3.5" />
                    <span>{t('form.absorb')}</span>
                </button>
            </div>

            <div className="px-3 py-2 border-b border-border/30 space-y-0.5">
                <p className="text-xs text-muted-foreground">{t('form.regexMembersHint')}</p>
                {showMatchCount && (
                    <p className="text-xs text-muted-foreground">{t('form.regexMatchCount', { count: matchCount })}</p>
                )}
                <p className="text-xs text-muted-foreground">{t('form.regexOrderHint')}</p>
            </div>

            <div className="flex-1 min-h-0">
                <MemberList
                    members={members}
                    onReorder={onReorder}
                />
            </div>
        </div>
    );
}

export function GroupEditor({
    initial,
    groupId,
    submitText,
    submittingText,
    isSubmitting,
    onSubmit,
    onCancel,
}: {
    initial?: {
        name?: string;
        mode?: GroupMode;
        relay_config?: Partial<GroupRelayConfig>;
        member_regex?: string;
        context_length?: number;
        members?: SelectedMember[];
    };
    groupId?: number; // 编辑已有分组时给出: 有主键才能查该组的探测历史, 新建时没有。
    submitText: string;
    submittingText: string;
    isSubmitting: boolean;
    onSubmit: (values: GroupEditorValues) => void;
    onCancel?: () => void;
}) {
    const t = useTranslations('group');
    const { data: grantCandidates = [] } = useChannelGrantList();
    const grantMembers = useMemo<SelectedMember[]>(() => grantCandidates.map((grant) => ({
        id: String(grant.id),
        channel_grant_id: grant.id,
        name: grant.model_name,
        enabled: grant.available,
        channel_id: grant.channel_id,
        channel_name: grant.channel_name,
        key_name: grant.key_name,
        protocols: grant.protocols,
    })), [grantCandidates]);

    const [groupName, setGroupName] = useState(initial?.name ?? '');
    const [mode, setMode] = useState<GroupMode>(initial?.mode ?? 'manual');
    const [relayConfig, setRelayConfig] = useState<GroupRelayConfig>(() => ({
        ...defaultRelayConfig,
        ...initial?.relay_config,
    }));
    const [memberRegex, setMemberRegex] = useState(initial?.member_regex ?? '');
    // 上下文窗口按字符串存: 空串表示不声明, 提交时再折算成数字, 免得 0 与"未填"混在一起。
    const [contextLength, setContextLength] = useState(
        initial?.context_length ? String(initial.context_length) : String(DEFAULT_CONTEXT_LENGTH)
    );
    const [selectedMembers, setSelectedMembers] = useState<SelectedMember[]>(initial?.members ?? []);
    // 探测历史弹窗：null 关闭，数字表示看哪个授权（grant）。
    const [historyGrantId, setHistoryGrantId] = useState<number | null>(null);
    const [removingIds, setRemovingIds] = useState<Set<string>>(new Set());
    // 初始渠道顺序只在挂载时折算一次: 提交时与当前顺序比对, 有变化才走顺序端点(独立于分组更新提交)。
    const initialChannelOrder = useMemo(() => channelOrderOf(initial?.members ?? []), [initial?.members]);

    const groupKey = normalizeKey(groupName);
    const trimmedMemberRegex = memberRegex.trim();
    const isRegexGroup = trimmedMemberRegex.length > 0;

    // 前端只做正则的可编译性预检拦截明显笔误; 后端以 regexp2(ECMAScript 语法)做权威校验, 不一致时返回 400。
    // 忽略大小写在后端写作开头的 (?i) 内联 flag, JS RegExp 不认识该语法, 预检需剥掉并转为原生 i flag,
    // 否则后端合法的写法会被前端误报「正则表达式无效」; 其余语法两引擎同方言, 直接编译即可。
    const memberRegexValid = useMemo(() => {
        if (!isRegexGroup) return true;
        return compileMemberRegex(trimmedMemberRegex) !== null;
    }, [isRegexGroup, trimmedMemberRegex]);

    const matchedModelChannels = useMemo(() => {
        if (!groupKey) return [];
        return grantMembers.filter((mc) => matchesGroupName(mc.name, groupKey));
    }, [groupKey, grantMembers]);

    const handleAddMember = useCallback((channel: SelectedMember) => {
        const key = memberKey(channel);
        setSelectedMembers((prev) => {
            if (prev.some((m) => m.id === key)) return prev;
            return [...prev, { ...channel, id: key }];
        });
    }, []);

    const autoAddDisabled = useMemo(() => {
        if (!groupKey || matchedModelChannels.length === 0) return true;
        const existing = new Set(selectedMembers.map((m) => m.id));
        return matchedModelChannels.every((mc) => existing.has(memberKey(mc)));
    }, [groupKey, matchedModelChannels, selectedMembers]);

    const handleAutoAdd = useCallback(() => {
        if (matchedModelChannels.length === 0) return;
        setSelectedMembers((prev) => {
            const existing = new Set(prev.map((m) => m.id));
            const toAdd = matchedModelChannels
                .filter((mc) => !existing.has(memberKey(mc)))
                .map((mc) => ({ ...mc, id: memberKey(mc) }));
            return toAdd.length ? [...prev, ...toAdd] : prev;
        });
    }, [matchedModelChannels]);

    // 按正则吸纳的预览口径与后端重算一致: 全部授权中模型名命中(部分匹配)的整组纳入,
    // 候选列表本身已按渠道、模型、凭据排序, 过滤即保持后端成员的优先级顺序。
    const regexMatchedMembers = useMemo(() => {
        if (!isRegexGroup || !memberRegexValid) return [];
        const re = compileMemberRegex(trimmedMemberRegex);
        if (!re) return [];
        return grantMembers.filter((member) => re.test(member.name));
    }, [isRegexGroup, memberRegexValid, trimmedMemberRegex, grantMembers]);

    const handleAbsorbByRegex = useCallback(() => {
        setSelectedMembers(regexMatchedMembers.map((member) => ({ ...member, id: memberKey(member) })));
    }, [regexMatchedMembers]);

    const handleRemoveMember = useCallback((id: string) => {
        setRemovingIds((prev) => new Set(prev).add(id));
        setTimeout(() => {
            setSelectedMembers((prev) => prev.filter((m) => m.id !== id));
            setRemovingIds((prev) => { const n = new Set(prev); n.delete(id); return n; });
        }, 200);
    }, []);

    const handleClearMembers = useCallback(() => {
        setSelectedMembers([]);
        setRemovingIds(new Set());
    }, []);

    // 正则分组允许暂无成员: 正则匹配的模型可能尚未配置, 保存后由后端定时与渠道变更重算自动吸纳;
    // 手动分组维持必须有成员的既有约束。
    const isValid = groupKey.length > 0 && memberRegexValid && (isRegexGroup || selectedMembers.length > 0);

    const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        if (!isValid) return;
        // 正则分组的渠道顺序相对初始有变化时随表单带出: 集合仍由正则定稿(members 仅作预览不提交整体替换),
        // 提交方先调顺序端点再走分组更新; 手动分组的顺序随 items 提交, 不带 channelOrder。
        const values: GroupEditorValues = {
            name: groupName,
            mode,
            relay_config: relayConfig,
            member_regex: trimmedMemberRegex,
            context_length: Number(contextLength.trim()) || 0,
            members: selectedMembers,
        };
        if (isRegexGroup) {
            const nextOrder = channelOrderOf(selectedMembers);
            if (!arraysEqual(nextOrder, initialChannelOrder)) values.channelOrder = nextOrder;
        }
        onSubmit(values);
    };


    return (
        <form onSubmit={handleSubmit} className="flex flex-col h-full min-h-0 ">
            <div className="flex-1 min-h-0 overflow-hidden px-1">
                <FieldGroup className="gap-4 flex flex-col min-h-0 h-full">
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                        <Field>
                            <FieldLabel htmlFor="group-name">{t('form.name')}</FieldLabel>
                            <Input
                                id="group-name"
                                value={groupName}
                                onChange={(e) => setGroupName(e.target.value)}
                                className="rounded-xl"
                            />
                        </Field>
                        <Field>
                            <FieldLabel htmlFor="group-mode">
                                {t('form.mode')}
                                <FieldHelp text={t('form.modeHint')} />
                            </FieldLabel>
                            <Select
                                value={mode}
                                onValueChange={(value) => setMode(value as GroupMode)}
                            >
                                <SelectTrigger id="group-mode" className="w-full rounded-xl">
                                    <SelectValue />
                                </SelectTrigger>
                                <SelectContent>
                                    <SelectItem value="manual">{t('form.manual')}</SelectItem>
                                    <SelectItem value="failover">{t('form.failover')}</SelectItem>
                                    <SelectItem value="roundrobin">{t('form.roundrobin')}</SelectItem>
                                </SelectContent>
                            </Select>
                        </Field>
                    </div>

                    {/* 成员正则: 非空时分组转为正则分组, 成员由正则在全部渠道模型上自动同步。 */}
                    <Field>
                        <FieldLabel htmlFor="group-member-regex">
                            {t('form.memberRegex')}
                            <FieldHelp text={t('form.memberRegexHint')} />
                        </FieldLabel>
                        <Input
                            id="group-member-regex"
                            value={memberRegex}
                            onChange={(e) => setMemberRegex(e.target.value)}
                            placeholder="^deepseek-v4-pro$"
                            className="rounded-xl font-mono text-sm"
                        />
                        {isRegexGroup && !memberRegexValid && (
                            <p className="text-xs text-destructive">{t('form.memberRegexInvalid')}</p>
                        )}
                    </Field>

                    {/* 上下文窗口: 对外声明给客户端, 决定它何时压缩历史。留空则不声明。 */}
                    <Field>
                        <FieldLabel htmlFor="group-context-length">
                            {t('form.contextLength')}
                            <FieldHelp text={t('form.contextLengthHint')} />
                        </FieldLabel>
                        <Input
                            id="group-context-length"
                            inputMode="numeric"
                            value={contextLength}
                            onChange={(e) => setContextLength(e.target.value)}
                            placeholder="128000"
                            className="rounded-xl font-mono text-sm"
                        />
                    </Field>

                    <Tabs defaultValue="members" className="flex flex-1 min-h-0">
                        <TabsList className={cn('grid w-full shrink-0', groupId ? 'grid-cols-3' : 'grid-cols-2')}>
                            <TabsTrigger value="members">{t('form.members')}</TabsTrigger>
                            <TabsTrigger value="relay">{t('form.relay')}</TabsTrigger>
                            {groupId !== undefined && (
                                <TabsTrigger value="probe">{t('probe.tab')}</TabsTrigger>
                            )}
                        </TabsList>

                        <TabsContent value="members" className="min-h-0 overflow-hidden">
                            {isRegexGroup ? (
                                <RegexMemberSection
                                    members={selectedMembers}
                                    matchCount={regexMatchedMembers.length}
                                    showMatchCount={memberRegexValid}
                                    onReorder={setSelectedMembers}
                                    onAbsorb={handleAbsorbByRegex}
                                    absorbDisabled={!memberRegexValid}
                                />
                            ) : (
                                <div className="grid h-full min-h-0 grid-cols-1 gap-4 md:grid-cols-2">
                                    <ModelPickerSection
                                        grantMembers={grantMembers}
                                        selectedMembers={selectedMembers}
                                        onAdd={handleAddMember}
                                        onAutoAdd={handleAutoAdd}
                                        autoAddDisabled={autoAddDisabled}
                                    />
                                    <SortSection
                                        members={selectedMembers}
                                        onReorder={setSelectedMembers}
                                        onRemove={handleRemoveMember}
                                        removingIds={removingIds}
                                        onClear={handleClearMembers}
                                    />
                                </div>
                            )}
                        </TabsContent>

                        <TabsContent value="relay" className="min-h-0 overflow-y-auto px-1">
                            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                                <Field>
                                    <FieldLabel htmlFor="group-retry-count">
                                        {t('form.retryCount')}
                                        <FieldHelp text={t('form.retryCountHint')} />
                                    </FieldLabel>
                                    <Input
                                        id="group-retry-count"
                                        type="number"
                                        inputMode="numeric"
                                        min={0}
                                        step={1}
                                        value={String(relayConfig.member_max_attempts)}
                                        onChange={(event) => {
                                            const value = Number.parseInt(event.target.value, 10);
                                            setRelayConfig((prev) => ({ ...prev, member_max_attempts: Number.isFinite(value) && value >= 1 ? value : 1 }));
                                        }}
                                        className="rounded-xl"
                                    />
                                </Field>
                                <Field>
                                    <FieldLabel htmlFor="group-retry-interval">
                                        {t('form.retryInterval')}
                                        <FieldHelp text={t('form.retryIntervalHint')} />
                                    </FieldLabel>
                                    <Input
                                        id="group-retry-interval"
                                        type="number"
                                        inputMode="numeric"
                                        min={1}
                                        step={1}
                                        value={String(relayConfig.member_retry_interval_seconds)}
                                        onChange={(event) => {
                                            const value = Number.parseInt(event.target.value, 10);
                                            setRelayConfig((prev) => ({ ...prev, member_retry_interval_seconds: Number.isFinite(value) && value >= 1 ? value : 1 }));
                                        }}
                                        className="rounded-xl"
                                    />
                                </Field>
                                <Field>
                                    <FieldLabel htmlFor="group-non-stream-timeout">
                                        {t('form.nonStreamTimeout')}
                                        <FieldHelp text={t('form.nonStreamTimeoutHint')} />
                                    </FieldLabel>
                                    <Input
                                        id="group-non-stream-timeout"
                                        type="number"
                                        inputMode="numeric"
                                        min={1}
                                        step={1}
                                        value={String(relayConfig.member_non_stream_response_timeout_seconds)}
                                        onChange={(event) => {
                                            const value = Number.parseInt(event.target.value, 10);
                                            setRelayConfig((prev) => ({ ...prev, member_non_stream_response_timeout_seconds: Number.isFinite(value) && value >= 1 ? value : 1 }));
                                        }}
                                        className="rounded-xl"
                                    />
                                </Field>
                                <Field>
                                    <FieldLabel htmlFor="group-stream-timeout">
                                        {t('form.streamTimeout')}
                                        <FieldHelp text={t('form.streamTimeoutHint')} />
                                    </FieldLabel>
                                    <Input
                                        id="group-stream-timeout"
                                        type="number"
                                        inputMode="numeric"
                                        min={1}
                                        step={1}
                                        value={String(relayConfig.member_stream_first_event_timeout_seconds)}
                                        onChange={(event) => {
                                            const value = Number.parseInt(event.target.value, 10);
                                            setRelayConfig((prev) => ({ ...prev, member_stream_first_event_timeout_seconds: Number.isFinite(value) && value >= 1 ? value : 1 }));
                                        }}
                                        className="rounded-xl"
                                    />
                                </Field>
                                <Field>
                                    <FieldLabel htmlFor="group-cooldown">
                                        {t('form.cooldown')}
                                        <FieldHelp text={t('form.cooldownHint')} />
                                    </FieldLabel>
                                    <Input
                                        id="group-cooldown"
                                        type="number"
                                        inputMode="numeric"
                                        min={1}
                                        step={1}
                                        value={String(relayConfig.member_cooldown_seconds)}
                                        onChange={(event) => {
                                            const value = Number.parseInt(event.target.value, 10);
                                            setRelayConfig((prev) => ({ ...prev, member_cooldown_seconds: Number.isFinite(value) && value >= 1 ? value : 1 }));
                                        }}
                                        className="rounded-xl"
                                    />
                                </Field>
                                <Field>
                                    <FieldLabel htmlFor="group-max-cooldown">
                                        {t('form.maxCooldown')}
                                        <FieldHelp text={t('form.maxCooldownHint')} />
                                    </FieldLabel>
                                    <Input
                                        id="group-max-cooldown"
                                        type="number"
                                        inputMode="numeric"
                                        min={1}
                                        step={1}
                                        value={String(relayConfig.member_max_cooldown_seconds)}
                                        onChange={(event) => {
                                            const value = Number.parseInt(event.target.value, 10);
                                            setRelayConfig((prev) => ({ ...prev, member_max_cooldown_seconds: Number.isFinite(value) && value >= 1 ? value : 1 }));
                                        }}
                                        className="rounded-xl"
                                    />
                                </Field>
                                <Field>
                                    <FieldLabel htmlFor="group-affinity">
                                        {t('form.affinity')}
                                        {/* 轮询按请求轮流起步, 亲和没有意义: 仅置灰提示, 提交值原样保留, 后端选路也不消费它。 */}
                                        <FieldHelp text={mode === 'roundrobin' ? t('form.affinityHintRoundrobin') : t('form.affinityHint')} />
                                    </FieldLabel>
                                    <Input
                                        id="group-affinity"
                                        type="number"
                                        inputMode="numeric"
                                        min={0}
                                        step={1}
                                        disabled={mode === 'roundrobin'}
                                        value={String(relayConfig.member_affinity_seconds)}
                                        onChange={(event) => {
                                            const value = Number.parseInt(event.target.value, 10);
                                            setRelayConfig((prev) => ({ ...prev, member_affinity_seconds: Number.isFinite(value) && value >= 0 ? value : 0 }));
                                        }}
                                        className="rounded-xl disabled:cursor-not-allowed disabled:opacity-60"
                                    />
                                </Field>
                            </div>
                        </TabsContent>

                        {groupId !== undefined && (
                            <TabsContent value="probe" className="min-h-0 overflow-hidden px-1">
                                <ProbeHistoryPanel groupId={groupId} onOpenMember={setHistoryGrantId} />
                            </TabsContent>
                        )}
                    </Tabs>
                </FieldGroup>
            </div>

            <div className="pt-4 mt-auto shrink-0">
                <div className="flex gap-2">
                    {onCancel && (
                        <Button type="button" variant="secondary" className="flex-1 rounded-xl h-11" onClick={onCancel}>
                            {t('detail.actions.cancel')}
                        </Button>
                    )}
                    <Button
                        type="submit"
                        disabled={!isValid || isSubmitting}
                        className="flex-1 rounded-xl h-11"
                    >
                        {isSubmitting ? submittingText : submitText}
                    </Button>
                </div>
            </div>

            {groupId !== undefined && (
                <ProbeHistoryDialog
            key={historyGrantId ?? 'none'}
                    grantId={historyGrantId}
                    onOpenChange={(open) => {
                        if (!open) setHistoryGrantId(null);
                    }}
                />
            )}
        </form>
    );
}
