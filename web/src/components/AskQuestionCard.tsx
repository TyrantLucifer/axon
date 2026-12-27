import { useEffect, useMemo, useState } from "react";
import {
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  HelpCircle,
  Loader2,
  Send,
  Sparkles,
} from "lucide-react";
import type { AskQuestionItem, AskQuestionSelection } from "../types";
import { formatAskQuestionReply } from "../utils/timeline";

interface Props {
  questions: AskQuestionItem[];
  answered: boolean;
  answerText?: string;
  disabled?: boolean;
  readOnly?: boolean;
  turnRunning?: boolean;
  onSubmit?: (answerText: string) => Promise<void>;
}

function createEmptySelections(count: number): AskQuestionSelection[] {
  return Array.from({ length: count }, () => ({
    selectedIndices: [],
    useOther: false,
    otherText: "",
  }));
}

function isSelectionFilled(sel?: AskQuestionSelection): boolean {
  if (!sel) return false;
  return (
    sel.selectedIndices.length > 0 ||
    (sel.useOther && sel.otherText.trim().length > 0)
  );
}

export function AskQuestionCard({
  questions,
  answered,
  answerText,
  disabled = false,
  readOnly = false,
  turnRunning = false,
  onSubmit,
}: Props) {
  const [selections, setSelections] = useState<AskQuestionSelection[]>(() =>
    createEmptySelections(questions.length)
  );
  const [submitting, setSubmitting] = useState(false);
  const [submittedText, setSubmittedText] = useState("");
  const [submitError, setSubmitError] = useState("");
  const [showResolvedDetail, setShowResolvedDetail] = useState(false);

  const effectiveAnswered = answered || Boolean(submittedText);
  const effectiveAnswerText = answerText || submittedText || undefined;

  useEffect(() => {
    setSelections((prev) => {
      if (prev.length === questions.length) return prev;
      return createEmptySelections(questions.length);
    });
  }, [questions.length]);

  const answeredCount = useMemo(
    () => selections.filter((s) => isSelectionFilled(s)).length,
    [selections]
  );

  const recommendedIndices = useMemo(
    () =>
      questions.map((q) => {
        if (q.multiSelect) {
          const all: number[] = [];
          q.options.forEach((o, idx) => {
            if (o.recommended) all.push(idx);
          });
          return all;
        }
        const first = q.options.findIndex((o) => Boolean(o.recommended));
        return first >= 0 ? [first] : [];
      }),
    [questions]
  );

  const hasAnyRecommended = useMemo(
    () => recommendedIndices.some((idxs) => idxs.length > 0),
    [recommendedIndices]
  );

  const toggleOption = (qIdx: number, optIdx: number, multiSelect: boolean) => {
    if (effectiveAnswered || readOnly || submitting) return;
    setSubmitError("");
    setSelections((prev) =>
      prev.map((sel, i) => {
        if (i !== qIdx) return sel;
        if (!multiSelect) {
          const already =
            !sel.useOther &&
            sel.selectedIndices.length === 1 &&
            sel.selectedIndices[0] === optIdx;
          return {
            ...sel,
            selectedIndices: already ? [] : [optIdx],
            useOther: false,
          };
        }
        const exists = sel.selectedIndices.includes(optIdx);
        return {
          ...sel,
          selectedIndices: exists
            ? sel.selectedIndices.filter((x) => x !== optIdx)
            : [...sel.selectedIndices, optIdx],
        };
      })
    );
  };

  const toggleOther = (qIdx: number, multiSelect: boolean) => {
    if (effectiveAnswered || readOnly || submitting) return;
    setSubmitError("");
    setSelections((prev) =>
      prev.map((sel, i) => {
        if (i !== qIdx) return sel;
        const nextUse = !sel.useOther;
        if (!multiSelect) {
          return {
            ...sel,
            selectedIndices: nextUse ? [] : sel.selectedIndices,
            useOther: nextUse,
          };
        }
        return {
          ...sel,
          useOther: nextUse,
        };
      })
    );
  };

  const updateOtherText = (qIdx: number, text: string, multiSelect: boolean) => {
    if (effectiveAnswered || readOnly || submitting) return;
    setSubmitError("");
    setSelections((prev) =>
      prev.map((sel, i) => {
        if (i !== qIdx) return sel;
        return {
          ...sel,
          selectedIndices: !multiSelect && text.length > 0 ? [] : sel.selectedIndices,
          useOther: true,
          otherText: text,
        };
      })
    );
  };

  const applyRecommended = () => {
    if (effectiveAnswered || readOnly || submitting) return;
    setSubmitError("");
    setSelections((prev) =>
      prev.map((sel, i) => {
        const recIdxs = recommendedIndices[i];
        if (!recIdxs || recIdxs.length === 0) return sel;
        return {
          selectedIndices: recIdxs.slice(),
          useOther: false,
          otherText: sel.otherText,
        };
      })
    );
  };

  const handleSubmit = async () => {
    if (effectiveAnswered || readOnly || disabled || submitting || !onSubmit) return;
    const formatted = formatAskQuestionReply(questions, selections).trim();
    if (!formatted) {
      setSubmitError("请先至少选择或填写一项回答");
      return;
    }
    setSubmitting(true);
    setSubmitError("");
    try {
      await onSubmit(formatted);
      setSubmittedText(formatted);
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : "提交回答失败");
    } finally {
      setSubmitting(false);
    }
  };

  const canSubmit =
    !effectiveAnswered && !readOnly && !disabled && !submitting && answeredCount > 0;

  return (
    <div className={`askq-card ${effectiveAnswered ? "is-answered" : "is-pending"}`}>
      <div className="askq-head">
        <div className="askq-head-left">
          <span className={`askq-badge ${effectiveAnswered ? "answered" : "pending"}`}>
            {effectiveAnswered ? <CheckCircle2 size={12} /> : <HelpCircle size={12} />}
            <span>
              {answered ? "已作答" : submittedText ? "已提交" : "待确认问题"}
            </span>
          </span>
          <span className="askq-meta">
            {questions.length > 1
              ? `共 ${questions.length} 题`
              : questions[0]?.multiSelect
              ? "多选题"
              : "单选题"}
          </span>
        </div>

        <div className="askq-head-right">
          {!effectiveAnswered && !readOnly && hasAnyRecommended && (
            <button
              type="button"
              className="askq-rec-fill-btn"
              disabled={submitting}
              onClick={applyRecommended}
              title="一键选中所有带推荐标记的选项（可再单独微调后提交）"
            >
              <Sparkles size={12} />
              <span>选中推荐项</span>
            </button>
          )}
          {effectiveAnswered && (
            <button
              type="button"
              className="askq-toggle-btn"
              onClick={() => setShowResolvedDetail((v) => !v)}
            >
              {showResolvedDetail ? (
                <ChevronDown size={13} />
              ) : (
                <ChevronRight size={13} />
              )}
              <span>{showResolvedDetail ? "收起原问题" : "查看原问题"}</span>
            </button>
          )}
        </div>
      </div>

      {effectiveAnswered && effectiveAnswerText && (
        <div className="askq-resolved-summary">
          <CheckCircle2 size={13} className="askq-resolved-icon" />
          <div className="askq-resolved-text">{effectiveAnswerText}</div>
        </div>
      )}

      {(!effectiveAnswered || showResolvedDetail) && (
        <div className="askq-questions">
          {questions.map((q, qIdx) => {
            const sel = selections[qIdx] ?? {
              selectedIndices: [],
              useOther: false,
              otherText: "",
            };
            const interactive = !effectiveAnswered && !readOnly;
            return (
              <div
                key={`${qIdx}-${q.question}`}
                className="askq-question-item"
                role={q.multiSelect ? "group" : "radiogroup"}
                aria-label={q.question}
              >
                <div className="askq-question-title-row">
                  {questions.length > 1 && (
                    <span className="askq-question-num">{qIdx + 1}</span>
                  )}
                  {q.header && (
                    <span className="askq-question-header">{q.header}</span>
                  )}
                  <div className="askq-question-text">{q.question}</div>
                  {questions.length > 1 && (
                    <span className="askq-mode-pill">
                      {q.multiSelect ? "多选" : "单选"}
                    </span>
                  )}
                </div>

                <div className="askq-options">
                  {q.options.map((opt, optIdx) => {
                    const selected = sel.selectedIndices.includes(optIdx);
                    return (
                      <button
                        key={`${optIdx}-${opt.rawLabel}`}
                        type="button"
                        role={q.multiSelect ? "checkbox" : "radio"}
                        aria-checked={selected}
                        disabled={!interactive || submitting}
                        className={`askq-option-btn ${
                          selected ? "is-selected" : ""
                        } ${opt.recommended ? "is-recommended" : ""}`}
                        onClick={() => toggleOption(qIdx, optIdx, q.multiSelect)}
                      >
                        <span
                          className={`askq-indicator ${
                            q.multiSelect ? "is-check" : "is-radio"
                          } ${selected ? "is-selected" : ""}`}
                        >
                          {selected && <Check size={11} strokeWidth={2.8} />}
                        </span>
                        <span className="askq-option-body">
                          <span className="askq-option-top">
                            <span className="askq-option-idx">{optIdx + 1}.</span>
                            <span className="askq-option-label">{opt.label}</span>
                            {opt.recommended && (
                              <span className="askq-rec-pill">推荐</span>
                            )}
                          </span>
                          {opt.description && (
                            <span className="askq-option-desc">
                              {opt.description}
                            </span>
                          )}
                        </span>
                      </button>
                    );
                  })}

                  {interactive && (
                    <div
                      className={`askq-other-row ${
                        sel.useOther ? "is-selected" : ""
                      }`}
                    >
                      <button
                        type="button"
                        role={q.multiSelect ? "checkbox" : "radio"}
                        aria-checked={sel.useOther}
                        disabled={submitting}
                        className={`askq-option-btn askq-other-trigger ${
                          sel.useOther ? "is-selected" : ""
                        }`}
                        onClick={() => toggleOther(qIdx, q.multiSelect)}
                      >
                        <span
                          className={`askq-indicator ${
                            q.multiSelect ? "is-check" : "is-radio"
                          } ${sel.useOther ? "is-selected" : ""}`}
                        >
                          {sel.useOther && <Check size={11} strokeWidth={2.8} />}
                        </span>
                        <span className="askq-option-body">
                          <span className="askq-option-top">
                            <span className="askq-option-label">
                              其他（自定义输入）
                            </span>
                          </span>
                        </span>
                      </button>
                      {sel.useOther && (
                        <input
                          type="text"
                          className="askq-other-input"
                          placeholder="输入你的自定义回答…"
                          value={sel.otherText}
                          disabled={submitting}
                          autoFocus
                          onChange={(e) =>
                            updateOtherText(qIdx, e.target.value, q.multiSelect)
                          }
                        />
                      )}
                    </div>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {submitError && <div className="askq-error">{submitError}</div>}

      {!effectiveAnswered && !readOnly && (
        <div className="askq-footer">
          <span className="askq-progress">
            {questions.length > 1
              ? answeredCount === questions.length
                ? `已全部选择（${answeredCount}/${questions.length}）`
                : `已选 ${answeredCount} / ${questions.length} 题`
              : answeredCount > 0
              ? "已选择，点击提交发送给助手"
              : "请选择选项或填写自定义回答"}
          </span>
          <button
            type="button"
            className="askq-submit-btn"
            disabled={!canSubmit}
            onClick={() => void handleSubmit()}
          >
            {submitting ? (
              <>
                <Loader2 size={13} className="spin" />
                <span>提交中…</span>
              </>
            ) : (
              <>
                <Send size={13} />
                <span>
                  {turnRunning
                    ? "加入队列提交"
                    : questions.length > 1 &&
                      answeredCount > 0 &&
                      answeredCount < questions.length
                    ? `提交已选 (${answeredCount}/${questions.length})`
                    : "提交回答"}
                </span>
              </>
            )}
          </button>
        </div>
      )}
    </div>
  );
}
