import { useCallback, useEffect, useState, type ReactNode } from "react";
import { useLocation } from "wouter";
import {
  BarChart3,
  BookOpen,
  Bot,
  Cpu,
  HardDriveDownload,
  Layers,
  MessageSquare,
  Puzzle,
  Server,
  ShieldCheck,
  Sparkles,
  Terminal,
  Wrench,
} from "lucide-react";
import { apiFetch } from "../../api/client";
import { AgentsPanel } from "../../components/AgentsPanel";
import { EnginesPanel } from "../../components/EnginesPanel";
import { ExtensionsPanel } from "../../components/ExtensionsPanel";
import { FeishuPanel } from "../../components/FeishuPanel";
import { NodesPanel } from "../../components/NodesPanel";
import { ProvidersPanel } from "../../components/ProvidersPanel";
import { normalizeThemeId } from "../../components/ThemeMenu";
import { UsagePanel } from "../../components/UsagePanel";
import { useUIStore, type SettingsSection } from "../../stores/uiStore";
import type { AgentPreset, NodeInfo, Project, Session, WorkerInfo } from "../../types";
import { BackupPanel } from "./BackupPanel";
import { CommandsPanel } from "./CommandsPanel";
import { ComplianceRoutingPanel } from "./ComplianceRoutingPanel";
import { SystemUpgradePanel } from "./SystemUpgradePanel";

interface SettingsViewProps {
  onOpenSession: (sessionId: string) => void;
  onOpenWorkspace: () => void;
}

const NAV_ITEMS: Array<{
  id: SettingsSection;
  label: string;
  icon: ReactNode;
}> = [
  { id: "routing", label: "合规路由", icon: <ShieldCheck size={15} /> },
  { id: "usage", label: "用量与速度", icon: <BarChart3 size={15} /> },
  { id: "feishu", label: "飞书集成", icon: <MessageSquare size={15} /> },
  { id: "infra", label: "引擎与节点", icon: <Server size={15} /> },
  { id: "extensions", label: "专家与扩展", icon: <Puzzle size={15} /> },
  { id: "backup", label: "备份与迁移", icon: <HardDriveDownload size={15} /> },
  { id: "system", label: "系统与升级", icon: <Wrench size={15} /> },
];

export function SettingsView({ onOpenSession, onOpenWorkspace }: SettingsViewProps) {
  const [, setLocation] = useLocation();
  const settingsSection = useUIStore((s) => s.settingsSection);
  const setSettingsSection = useUIStore((s) => s.setSettingsSection);
  const theme = useUIStore((s) => s.theme);
  const setSelectedSessionId = useUIStore((s) => s.setSelectedSessionId);

  const [infraTab, setInfraTab] = useState<"engines" | "providers" | "nodes">("engines");
  const [extTab, setExtTab] = useState<"agents" | "extensions" | "commands">("agents");
  const [workers, setWorkers] = useState<WorkerInfo[]>([]);
  const [projects, setProjects] = useState<Project[]>([]);

  const loadMetadata = useCallback(async () => {
    try {
      const [wData, pData] = await Promise.all([
        apiFetch<{ workers?: WorkerInfo[] }>("/api/v1/workers").catch(() => ({ workers: [] })),
        apiFetch<{ projects?: Project[] }>("/api/v1/projects").catch(() => ({ projects: [] })),
      ]);
      setWorkers(wData.workers ?? []);
      setProjects(pData.projects ?? []);
    } catch {
      // ignore transient metadata load error
    }
  }, []);

  useEffect(() => {
    void loadMetadata();
  }, [loadMetadata]);

  const handleLaunchPreset = async (preset: AgentPreset, projectId?: string) => {
    try {
      const created = await apiFetch<Session>("/api/v1/sessions", {
        method: "POST",
        body: JSON.stringify({
          project_id: projectId || "",
          agent_preset_id: preset.id,
        }),
      });
      if (created?.id) {
        setSelectedSessionId(created.id);
        onOpenWorkspace();
      }
    } catch {
      // ignore transient error
    }
  };

  const handleStartRemoteSession = async (node: NodeInfo, workdir?: string) => {
    try {
      const preferredWorker = node.workers && node.workers.length > 0 ? node.workers[0] : "";
      const created = await apiFetch<Session>("/api/v1/sessions", {
        method: "POST",
        body: JSON.stringify({
          node_id: node.is_local ? "" : node.id,
          repo_path: node.is_local ? "" : workdir || node.default_workdir || "",
          worker: preferredWorker,
          title: node.is_local ? "新对话" : `[${node.name}] 新对话`,
        }),
      });
      if (created?.id) {
        setSelectedSessionId(created.id);
        onOpenWorkspace();
      }
    } catch {
      // ignore transient error
    }
  };

  const handleOpenSession = (sessionId: string) => {
    setSelectedSessionId(sessionId);
    onOpenSession(sessionId);
  };

  return (
    <div className="ax-page">
      <div className="ax-settings-layout">
        <nav className="ax-settings-nav" aria-label="设置分类">
          {NAV_ITEMS.map((item) => (
            <button
              key={item.id}
              type="button"
              className={`ax-settings-nav-item ${settingsSection === item.id ? "is-active" : ""}`}
              onClick={() => setSettingsSection(item.id)}
            >
              {item.icon}
              <span>{item.label}</span>
            </button>
          ))}
          <button
            type="button"
            className="ax-settings-nav-item"
            onClick={() => setLocation("/guide")}
          >
            <BookOpen size={15} />
            <span>使用指南</span>
          </button>
        </nav>

        <div className="ax-settings-content">
          {settingsSection === "routing" && <ComplianceRoutingPanel workers={workers} />}

          {settingsSection === "usage" && (
            <UsagePanel onOpenSession={handleOpenSession} />
          )}

          {settingsSection === "feishu" && (
            <FeishuPanel onOpenSession={handleOpenSession} />
          )}

          {settingsSection === "infra" && (
            <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
              <div className="ax-segmented" role="tablist" aria-label="基础设施子页面" style={{ width: "fit-content" }}>
                <button
                  type="button"
                  role="tab"
                  aria-selected={infraTab === "engines"}
                  className={`ax-segmented-btn ${infraTab === "engines" ? "is-active" : ""}`}
                  onClick={() => setInfraTab("engines")}
                  style={{ display: "inline-flex", alignItems: "center", gap: 6 }}
                >
                  <Cpu size={13} />
                  <span>托管引擎</span>
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={infraTab === "providers"}
                  className={`ax-segmented-btn ${infraTab === "providers" ? "is-active" : ""}`}
                  onClick={() => setInfraTab("providers")}
                  style={{ display: "inline-flex", alignItems: "center", gap: 6 }}
                >
                  <Layers size={13} />
                  <span>模型供应商</span>
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={infraTab === "nodes"}
                  className={`ax-segmented-btn ${infraTab === "nodes" ? "is-active" : ""}`}
                  onClick={() => setInfraTab("nodes")}
                  style={{ display: "inline-flex", alignItems: "center", gap: 6 }}
                >
                  <Server size={13} />
                  <span>算力节点</span>
                </button>
              </div>

              {infraTab === "engines" ? (
                <EnginesPanel
                  workers={workers}
                  onChanged={() => void loadMetadata()}
                />
              ) : infraTab === "providers" ? (
                <ProvidersPanel onChanged={() => void loadMetadata()} />
              ) : (
                <NodesPanel
                  theme={normalizeThemeId(theme)}
                  onStartRemoteSession={(node, wd) => void handleStartRemoteSession(node, wd)}
                />
              )}
            </div>
          )}

          {settingsSection === "extensions" && (
            <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
              <div className="ax-segmented" role="tablist" aria-label="专家与扩展子页面" style={{ width: "fit-content" }}>
                <button
                  type="button"
                  role="tab"
                  aria-selected={extTab === "agents"}
                  className={`ax-segmented-btn ${extTab === "agents" ? "is-active" : ""}`}
                  onClick={() => setExtTab("agents")}
                  style={{ display: "inline-flex", alignItems: "center", gap: 6 }}
                >
                  <Bot size={13} />
                  <span>专家预设（含 RSI）</span>
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={extTab === "extensions"}
                  className={`ax-segmented-btn ${extTab === "extensions" ? "is-active" : ""}`}
                  onClick={() => setExtTab("extensions")}
                  style={{ display: "inline-flex", alignItems: "center", gap: 6 }}
                >
                  <Sparkles size={13} />
                  <span>Skills &amp; MCP</span>
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={extTab === "commands"}
                  className={`ax-segmented-btn ${extTab === "commands" ? "is-active" : ""}`}
                  onClick={() => setExtTab("commands")}
                  style={{ display: "inline-flex", alignItems: "center", gap: 6 }}
                >
                  <Terminal size={13} />
                  <span>命令中心</span>
                </button>
              </div>

              {extTab === "agents" ? (
                <AgentsPanel
                  workers={workers}
                  projects={projects}
                  onLaunchPreset={(preset, projectId) =>
                    void handleLaunchPreset(preset, projectId)
                  }
                />
              ) : extTab === "extensions" ? (
                <ExtensionsPanel />
              ) : (
                <CommandsPanel workers={workers} />
              )}
            </div>
          )}

          {settingsSection === "backup" && <BackupPanel />}

          {settingsSection === "system" && <SystemUpgradePanel />}
        </div>
      </div>
    </div>
  );
}
