import { useState } from 'react';
import { Check, FlaskConical, Loader2, X } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { Protocol } from '@/api/channel';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';

// ModelTestState 是单个「模型 x 凭据」最近一次测试的结果; pending 时其余字段未定。
export type ModelTestState = { pending: boolean; success?: boolean; protocol?: number; error?: string };

// 协议位的短名, 与授权矩阵的列顺序一致; 测试菜单按它列出可单独验证的协议。
const PROTOCOL_OPTIONS = [
    { bit: Protocol.OpenAIChatCompletion, label: 'Chat' },
    { bit: Protocol.OpenAIResponse, label: 'Response' },
    { bit: Protocol.AnthropicMessage, label: 'Message' },
    { bit: Protocol.TypeSafeSystemOne, label: 'SystemOne' },
] as const;

// ModelTestCell 是模型行的测试入口: 对单个模型发一次真实请求, 结果直接用图标表示。
// 默认测该模型在当前凭据下已勾的全部协议, 菜单里可以只测其中一种 —— 想确认"这一位到底生效没有"时用后者。
// 失败只把上游原文放进悬浮提示, 不弹面板: 模型多时弹窗会盖住矩阵, 反而看不清是哪一行。
export function ModelTestCell({ modelName, protocols, state, onTest, disabled }: {
    modelName: string;
    protocols: number; // 该模型在当前凭据下的授权协议位。
    state?: ModelTestState;
    onTest: (protocols: number) => void;
    disabled: boolean;
}) {
    const t = useTranslations('channel.form');
    const [open, setOpen] = useState(false);
    const options = PROTOCOL_OPTIONS.filter((option) => (protocols & option.bit) !== 0);

    if (state?.pending) {
        return (
            <span className="w-7 flex justify-center">
                <Loader2 className="size-3.5 animate-spin text-muted-foreground" />
            </span>
        );
    }

    const icon = state?.success === true
        ? <Check className="size-3.5 text-emerald-500" />
        : state?.success === false
            ? <X className="size-3.5 text-destructive" />
            : <FlaskConical className="size-3.5" />;

    return (
        <span className="w-7 flex justify-center">
            <Popover open={open} onOpenChange={setOpen}>
                <PopoverTrigger asChild>
                    <button
                        type="button"
                        disabled={disabled || options.length === 0}
                        title={state?.success === false ? (state.error || modelName) : t('modelTest')}
                        className="rounded p-0.5 text-muted-foreground hover:bg-muted disabled:cursor-not-allowed disabled:opacity-40"
                    >
                        {icon}
                    </button>
                </PopoverTrigger>
                <PopoverContent className="w-52 p-1" align="start">
                    <button
                        type="button"
                        className="w-full rounded px-2 py-1.5 text-left text-xs hover:bg-muted"
                        onClick={() => { onTest(protocols); setOpen(false); }}
                    >
                        {t('modelTestAll')}
                    </button>
                    <div className="my-1 h-px bg-border" />
                    {options.map((option) => (
                        <button
                            key={option.bit}
                            type="button"
                            className="w-full rounded px-2 py-1.5 text-left text-xs hover:bg-muted"
                            onClick={() => { onTest(option.bit); setOpen(false); }}
                        >
                            {option.label}
                        </button>
                    ))}
                </PopoverContent>
            </Popover>
        </span>
    );
}
