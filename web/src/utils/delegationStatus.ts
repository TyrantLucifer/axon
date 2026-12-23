export function delegationStatusLabel(status: string): string {
  switch (status) {
    case "pending": return "等待派发";
    case "deferred": return "已受理，升级结束后自动执行，请勿重复派发";
    case "dispatching": return "正在派发";
    case "retry_wait": return "等待自动重试";
    case "running": return "执行中";
    case "completed": return "已完成";
    case "failed": return "执行失败";
    case "cancelled": return "已取消";
    default: return status;
  }
}
