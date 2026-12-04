import { Activity, CloudUpload, Clock, Pause, Play, ShieldBan, SkipForward } from "lucide-react";
import { useTranslation } from "react-i18next";
import type { ServerStatus } from "../types";
import { formatItemTitle, serverApi } from "../api";
import { useLocaleFormat } from "../utils/format";
import { InfoPopover } from "./Controls";
import { ScanStats } from "./ScanStats";
import { useState, type ReactNode } from "react";

function OperationPanel({title,icon,state,actions,children}: {title:string;icon:ReactNode;state:ReactNode;actions?:ReactNode;children:ReactNode}) {
  return <section className="operation-panel" aria-label={title}>
    <div className="section-head-row"><h3 className="operation-title">{icon}{title}</h3><div className="action-group">{state}{actions}</div></div>
    {children}
  </section>;
}

export function EngineOperations({status,serverId,canScan,elapsed,pauseCountdown,onSkip,onBlock,onHistory,onTransfers,toast}: {
  status:ServerStatus;serverId:string;canScan:boolean;elapsed:string;pauseCountdown:string;onSkip:()=>void;onBlock:()=>void;
  onHistory:(status:string)=>void;onTransfers:(event:React.MouseEvent<HTMLAnchorElement>)=>void;toast:(message:string)=>void;
}) {
  const {t}=useTranslation();const {fmtNum,fmtBytes}=useLocaleFormat();const [busy,setBusy]=useState(false);
  const {daemon,plex,uploads}=status;const summary=uploads?.summary;const current=daemon.current_item;
  const state=!plex.connected ? "disconnected" : daemon.paused ? "paused" : current || daemon.state === "scanning" ? "active" : ["budget_wait","quiet_hours","paused_streams","starting"].includes(daemon.state) ? daemon.state : "idle";
  const active=uploads?.active;
  const progress=active?.total_bytes ? Math.min(100,Math.round(active.bytes*100/active.total_bytes)) : undefined;
  async function pauseTransfers(){setBusy(true);try {await serverApi(serverId,"/uploads/pause","POST",{paused:!uploads?.paused});toast(t("upload.action_done"));}catch(reason){toast((reason as Error).message);}finally{setBusy(false);}}
  return <div className="engine-operations">
    <OperationPanel title={t("overview.plex_operations")} icon={<Activity size={17} aria-hidden="true" />} state={<><span className={`badge st-${["budget_wait","quiet_hours","paused_streams"].includes(state) ? "paused" : state}`}>{t(`status.${state}`)}</span>{pauseCountdown && <span className="badge st-paused tabular-nums" title={t("overview.pause_duration")}>{pauseCountdown}</span>}{daemon.detail && <InfoPopover text={daemon.detail}/>}</>}>
      {current ? <div className="operation-current"><div className="section-head-row"><strong title={formatItemTitle(current)}>{formatItemTitle(current)}</strong>
        {elapsed && <span className="small muted tabular-nums field-label-row"><Clock size={12}/>{elapsed}</span>}</div>
        <span className="small muted">{current.library}</span>
        {canScan && <div className="action-group"><button type="button" className="btn btn-xs" onClick={onSkip}><SkipForward size={13}/>{t("overview.skip_current")}</button>
          <button type="button" className="btn btn-xs" onClick={onBlock}><ShieldBan size={13}/>{t("overview.ignore_current")}</button></div>}
      </div> : <span className="small muted">{plex.connected ? t("overview.all_caught_up") : t("modal.streams_offline")}</span>}
      <ScanStats summary={daemon.scan_summary || {completed:0,retries:0,failed:0}} onSelect={(value)=>onHistory(value === "exhausted" ? "failed" : value)} />
      {daemon.next_up && <div className="small muted operation-next">{t("overview.up_next")} <strong>{formatItemTitle(daemon.next_up)}</strong></div>}
    </OperationPanel>
    {(uploads?.enabled || uploads?.demo) && <OperationPanel title={t("overview.transfer_operations")} icon={<CloudUpload size={17} aria-hidden="true" />}
      state={<span className={`badge st-${uploads.paused ? "paused" : active ? "active" : "pending"}`}>{t(uploads.paused ? "status.paused" : active ? "status.active" : "status.idle")}</span>}
      actions={canScan && <button type="button" className="btn btn-xs" aria-label={t(uploads.paused ? "upload.resume" : "upload.pause")} disabled={busy} onClick={()=>void pauseTransfers()}>{uploads.paused ? <Play size={13}/> : <Pause size={13}/>}</button>}>
      {active ? <div className="operation-current"><strong>{active.title || t("upload.status.uploading")}</strong><span className="small muted">{t(`upload.kind.${active.kind || "upload"}`)}</span>
        <div className="progress-track" role="progressbar" aria-label={t("upload.progress")} aria-valuenow={progress} aria-valuemin={0} aria-valuemax={100}><div className="progress-fill progress-amber" style={{width:`${progress ?? 100}%`}} /></div>
        <span className="small muted tabular-nums">{progress != null ? `${progress}% · ` : ""}{fmtBytes(active.speed)}/s</span>
      </div> : <span className="small muted">{t(uploads.paused ? "upload.pause" : "overview.all_caught_up")}</span>}
      {summary && <div className="operation-metrics">{([
        ["upload.status.waiting_scan",summary.waiting,"pending"],["upload.status.queued",summary.pending,"queued"],
        ["upload.status.uploading",summary.active,"active"],["upload.status.failed",summary.failed,"exhausted"],
      ] as const).map(([label,count,tone])=><span className="operation-metric" key={label}><strong className={`badge st-${tone}`}>{fmtNum(count)}</strong><span>{t(label)}</span></span>)}</div>}
      <a className="btn btn-xs btn-ghost operation-link" href="/activity/uploads" onClick={onTransfers}>{t("nav.uploads")} →</a>
    </OperationPanel>}
  </div>;
}
