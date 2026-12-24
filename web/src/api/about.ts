// about.ts — 「关于」页的版本信息 API（/v1/about）。
//
// 唯一权威来源是运行中二进制内嵌的 RELEASE_VERSION.json（后端
// about_version.go）：它记录构建时实际绑定的发布源码，而不是构建机器
// 的 Git checkout 状态。dev 构建没有发布元数据时 has_release=false，
// 页面显示「开发构建」，不猜版本。
import { request } from './client';

export interface ReleaseInfo {
  version: string;
  release_tag: string;
  backend_commit: string;
  release_branch_head_at_signing: string;
  release_date: string;
  web_hash: string;
  web_hash_kind: string;
  teamharness_version: string;
  teamharness_source_tree: string;
  commit_url: string;
  tag_url?: string;
}

export interface AboutInfo {
  manager_version: string;
  has_release: boolean;
  release?: ReleaseInfo;
}

export function getAboutInfo() {
  return request<AboutInfo>('GET', '/about');
}
