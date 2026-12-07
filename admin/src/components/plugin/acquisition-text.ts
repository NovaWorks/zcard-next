// 获取意向的阶段、原因与创建失败的文字。未知原因原样附在通用说明后面，不丢信息。
import { $t } from "@/locales";
import type {
  AcquisitionKind,
  AcquisitionPhase,
} from "@/service/api/plugin";

const phases: Record<AcquisitionPhase, App.I18n.I18nKey> = {
  awaiting_payment: "plugin.acqStepPay",
  installing: "plugin.acqStepInstall",
  enabled: "plugin.acqStepEnabled",
  needs_confirmation: "plugin.acqNeedsConfirm",
  failed: "plugin.acqFailed",
  expired: "plugin.acqExpired",
};
export const phaseText = (phase: AcquisitionPhase) =>
  phases[phase] ? $t(phases[phase]) : phase;

const kinds: Record<AcquisitionKind, App.I18n.I18nKey> = {
  purchase: "plugin.acqPurchase",
  renew: "plugin.acqRenew",
  trial: "plugin.acqTrial",
};
export const kindText = (kind: AcquisitionKind) =>
  kinds[kind] ? $t(kinds[kind]) : kind;

const reasons: Record<string, App.I18n.I18nKey> = {
  scopes_unconfirmed: "plugin.acqReasonUnconfirmed",
  version_withdrawn: "plugin.acqReasonWithdrawn",
  version_out_of_range: "plugin.acqReasonOutOfRange",
  scopes_changed: "plugin.acqReasonScopes",
  security_revoked: "plugin.acqReasonRevoked",
  downgrade: "plugin.acqReasonDowngrade",
  state_changed: "plugin.acqReasonState",
  pair_expired: "plugin.acqReasonPairExpired",
  market_changed: "plugin.acqReasonMarketChanged",
  artifact_unavailable: "plugin.acqReasonArtifact",
  download_failed: "plugin.acqReasonDownload",
  market_unavailable: "plugin.acqReasonMarket",
};
export function reasonText(reason?: string) {
  if (!reason) return "";
  return reasons[reason]
    ? $t(reasons[reason])
    : `${$t("plugin.acqReasonOther")}（${reason}）`;
}

// 创建接口的错误原因（服务端 reason 字段）。
const createErrors: Record<string, App.I18n.I18nKey> = {
  "plugin.ACQUISITION_SCOPES_MISMATCH": "plugin.acqErrorScopes",
  "plugin.MARKET_VERSION_WITHDRAWN": "plugin.acqErrorWithdrawn",
  "plugin.BINDING_PENDING": "plugin.acqErrorBindingPending",
  "plugin.ACQUISITION_LIMIT": "plugin.acqErrorLimit",
  "plugin.MARKET_UNAVAILABLE": "plugin.marketOffline",
  "plugin.LICENSING_UNAVAILABLE": "plugin.licenseNotReady",
  "plugin.BINDING_FAILED": "plugin.acqErrorBinding",
};
export function createErrorText(error: unknown) {
  const reason = (error as any)?.response?.data?.reason;
  if (typeof reason === "string" && createErrors[reason])
    return $t(createErrors[reason]);
  return typeof reason === "string" && reason
    ? `${$t("plugin.acqErrorGeneric")}（${reason}）`
    : $t("plugin.acqErrorGeneric");
}
