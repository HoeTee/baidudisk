import {useCallback, useEffect, useRef, useState} from 'react'
import {useMediaQuery} from '@astryxdesign/core/hooks'
import {
  Layout,
  LayoutHeader,
  LayoutContent,
  LayoutPanel,
  VStack,
  HStack,
  StackItem,
} from '@astryxdesign/core/Layout'
import {Text, Heading} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {List, ListItem} from '@astryxdesign/core/List'
import {FileInput} from '@astryxdesign/core/FileInput'
import {Tab, TabList} from '@astryxdesign/core/TabList'
import {AspectRatio} from '@astryxdesign/core/AspectRatio'
import {browseKindForCategory, browseKindLabel, type BrowseKind, type DiskFile} from '../browse'
import {officeExtension, wopiHostPageUrl, type OfficeSession} from '../office'
import {
  currentAccount,
  denialMessage,
  downloadFile,
  fetchEditorUrl,
  filesByKind,
  listFiles,
  listSharedDrives,
  personalFolder,
  uploadFiles,
  type SharedDrive,
} from '../session'
import {deleteFile} from '../lifecycle-api'
import ArchivePanel from './archive-panel'
import DashboardView from './dashboard-view'
import OpenShareView from './open-share-view'
import PreviewPane from './preview-pane'
import SectionTabs, {type Section} from './section-tabs'
import ShareView from './share-view'
import TransferControls from './transfer-controls'

const FILE_PANEL_ID = 'file-kind-panel'
const MODE_PANEL_ID = 'file-mode-panel'

type FileMode = 'files' | 'share' | 'open' | 'dashboard'
const LIST_ERROR = '读取文件列表失败。'

const FILE_TABS: {kind: BrowseKind; label: string}[] = [
  {kind: 'all', label: '全部'},
  {kind: 'image', label: '图片'},
  {kind: 'video', label: '视频'},
  {kind: 'document', label: '文档'},
  {kind: 'audio', label: '音频'},
  {kind: 'other', label: '其他'},
]

function isBrowseKind(value: string): value is BrowseKind {
  return FILE_TABS.some((tab) => tab.kind === value)
}

function chosenFiles(value: File | File[] | null): File[] {
  if (value == null) return []
  return Array.isArray(value) ? value : [value]
}

function isArchiveName(name: string) {
  const lower = name.toLowerCase()
  return lower.endsWith('.zip') || lower.endsWith('.rar')
}

type SharedSection = {
  drive: SharedDrive
  files: DiskFile[]
}

type OpenArchive = {
  file: DiskFile
  folderId: string
}

function FileRow({
  file,
  isSelected,
  onSelect,
  onDownload,
  onEdit,
  onPreview,
  onArchive,
  onShare,
  onVersions,
  onDelete,
}: {
  file: DiskFile
  isSelected: boolean
  onSelect: () => void
  onDownload: (file: DiskFile) => void
  onEdit: (file: DiskFile) => void
  onPreview: (file: DiskFile) => void
  onArchive: (file: DiskFile) => void
  onShare: (file: DiskFile) => void
  onVersions: (file: DiskFile) => void
  onDelete: (file: DiskFile) => void
}) {
  return (
    <ListItem
      label={file.name}
      description={`${file.size} 字节，${browseKindLabel(browseKindForCategory(file.category))}`}
      isSelected={isSelected}
      onClick={onSelect}
      endContent={
        <HStack gap={2} wrap="wrap">
          {isArchiveName(file.name) ? (
            <Button label="查看内容" size="sm" onClick={() => onArchive(file)} />
          ) : null}
          {officeExtension(file.name) ? (
            <Button label="编辑" size="sm" onClick={() => onEdit(file)} />
          ) : null}
          <Button
            label="预览"
            size="sm"
            data-preview-file={file.name}
            onClick={() => onPreview(file)}
          />
          <Button label="分享" size="sm" onClick={() => onShare(file)} />
          <Button label="下载" size="sm" onClick={() => onDownload(file)} />
          <Button label="版本" size="sm" onClick={() => onVersions(file)} />
          <Button label="删除" size="sm" variant="destructive" onClick={() => onDelete(file)} />
        </HStack>
      }
    />
  )
}

function editorBody(session: Exclude<OfficeSession, {phase: 'closed'}>) {
  switch (session.phase) {
    case 'opening':
      return <Text type="body">正在打开编辑器。</Text>
    case 'failed':
      return <Banner status="error" title={session.message} container="section" />
    case 'ready':
      return (
        <AspectRatio ratio={4 / 3} fit="cover">
          {/* The host page posts into an iframe named wopi_frame. This one stays unnamed. */}
          <iframe
            src={session.hostPageUrl}
            title={session.file.name}
            allow="clipboard-read; clipboard-write"
            sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-top-navigation allow-popups-to-escape-sandbox"
          />
        </AspectRatio>
      )
    default: {
      const _exhaustive: never = session
      return _exhaustive
    }
  }
}

function EditorSurface({
  session,
  onClose,
}: {
  session: Exclude<OfficeSession, {phase: 'closed'}>
  onClose: () => void
}) {
  return (
    <VStack gap={3}>
      <HStack gap={3} vAlign="center">
        <StackItem size="fill">
          <Heading level={2}>{session.file.name}</Heading>
        </StackItem>
        <Button label="关闭" onClick={onClose} />
      </HStack>
      {editorBody(session)}
    </VStack>
  )
}

export default function DetailPage({
  token,
  onLogout,
  section,
  onSection,
  onOpenTrash,
  onOpenLogs,
  onOpenVersions,
}: {
  token: string
  onLogout: () => void
  section: Section
  onSection: (value: Section) => void
  onOpenTrash: () => void
  onOpenVersions: (file: DiskFile) => void
  onOpenLogs: () => void
}) {
  const isNarrow = useMediaQuery('(max-width: 1024px)', true)
  const [username, setUsername] = useState('')
  const [role, setRole] = useState('')
  const [folderId, setFolderId] = useState<string | null>(null)
  const [kind, setKind] = useState<BrowseKind>('all')
  const [files, setFiles] = useState<DiskFile[]>([])
  const [shared, setShared] = useState<SharedSection[]>([])
  const [office, setOffice] = useState<OfficeSession>({phase: 'closed'})
  const [selectedFileId, setSelectedFileId] = useState<string | null>(null)
  const [selected, setSelected] = useState<File | File[] | null>(null)
  const [error, setError] = useState('')
  const [isUploading, setIsUploading] = useState(false)
  const [archive, setArchive] = useState<OpenArchive | null>(null)
  const [preview, setPreview] = useState<DiskFile | null>(null)
  const [mode, setMode] = useState<FileMode>('files')
  const [shareItemId, setShareItemId] = useState('')
  const kindRef = useRef(kind)
  const loadSeq = useRef(0)
  const uploadingRef = useRef(false)
  kindRef.current = kind

  const loadFiles = useCallback(
    async (folder: string, nextKind: BrowseKind) => {
      const seq = ++loadSeq.current
      try {
        const listed = await filesByKind(token, folder, nextKind)
        if (seq !== loadSeq.current) return
        if (listed.status === 401) {
          onLogout()
          return
        }
        if (listed.status !== 200) {
          setFiles([])
          setError(LIST_ERROR)
          return
        }
        setError((current) => (current === LIST_ERROR ? '' : current))
        setFiles(listed.files)
      } catch {
        if (seq !== loadSeq.current) return
        setFiles([])
        setError(LIST_ERROR)
      }
    },
    [onLogout, token],
  )

  const loadShared = useCallback(async () => {
    const drives = await listSharedDrives(token)
    if (drives.status === 401) {
      onLogout()
      return
    }
    if (drives.status !== 200) {
      setError('读取共享盘失败。')
      setShared([])
      return
    }
    const sections: SharedSection[] = []
    for (const drive of drives.drives) {
      const listedDrive = await listFiles(token, drive.rootFolderId)
      if (listedDrive.status === 401) {
        onLogout()
        return
      }
      if (listedDrive.status !== 200) {
        setError('读取共享盘文件失败。')
        continue
      }
      sections.push({drive, files: listedDrive.files})
    }
    setShared(sections)
  }, [onLogout, token])

  useEffect(() => {
    let active = true
    const readAccount = async () => {
      const me = await currentAccount(token)
      if (!active) return
      if (me.status === 401) {
        onLogout()
        return
      }
      if (!me.body) {
        setError('没有读到当前账号。')
        return
      }
      setUsername(me.body.username)
      setRole(me.body.role)
      const folder = await personalFolder(token)
      if (!active) return
      if (folder.status === 401) {
        onLogout()
        return
      }
      if (!folder.folder) {
        setError('没有找到个人文件夹。')
        return
      }
      setError('')
      setFolderId(folder.folder.id)
      await loadShared()
    }
    void readAccount()
    return () => {
      active = false
    }
  }, [loadShared, onLogout, token])

  useEffect(() => {
    if (!folderId) return
    setFiles([])
    void loadFiles(folderId, kind)
  }, [folderId, kind, loadFiles])

  useEffect(() => {
    return () => {
      document.querySelectorAll('[data-astryx-live-region]').forEach((node) => node.remove())
    }
  }, [])

  const upload = async () => {
    const batch = chosenFiles(selected)
    if (batch.length === 0) {
      setError('先选择文件。')
      return
    }
    if (!folderId) {
      setError('没有找到个人文件夹。')
      return
    }
    if (uploadingRef.current) return
    uploadingRef.current = true
    setError('')
    setIsUploading(true)
    try {
      const results = await uploadFiles(token, folderId, batch)
      if (results.some((result) => result.status === 401)) {
        onLogout()
        return
      }
      const failed = results.filter((result) => result.status !== 201)
      if (failed.length === 0) {
        setSelected(null)
        await loadFiles(folderId, kindRef.current)
        return
      }
      await loadFiles(folderId, kindRef.current)
      if (failed.some((result) => result.status === 507)) {
        setError('已超过配额。1 G = 1 GiB = 1,073,741,824 字节。')
        return
      }
      setError(`这些文件没有上传完成：${failed.map((result) => result.name).join('、')}。`)
    } catch {
      setError('上传没有完成。')
    } finally {
      uploadingRef.current = false
      setIsUploading(false)
    }
  }

  const download = async (file: DiskFile) => {
    setError('')
    const result = await downloadFile(token, file)
    if (!result.ok) {
      setError(
        result.reason
          ? denialMessage(result.reason)
          : '下载被拒绝，响应不是文件内容。',
      )
    }
  }

  const remove = async (file: DiskFile) => {
    setError('')
    const result = await deleteFile(token, file.id)
    if (result.status === 401) {
      onLogout()
      return
    }
    if (result.status !== 204 && result.status !== 200) {
      setError('删除没有完成。')
      return
    }
    if (folderId) {
      await loadFiles(folderId, kindRef.current)
    }
    await loadShared()
  }

  const openOffice = async (file: DiskFile) => {
    setError('')
    setArchive(null)
    setPreview(null)
    setOffice({phase: 'opening', file})
    try {
      const result = await fetchEditorUrl(token, file.id, 'edit')
      if (result.status === 401) {
        onLogout()
        return
      }
      setOffice((current) => {
        if (current.phase === 'closed') {
          return current
        }
        if (current.file.id !== file.id) {
          return current
        }
        if (result.status !== 200 || !result.editor) {
          return {phase: 'failed', file, message: '无法打开编辑器。'}
        }
        return {
          phase: 'ready',
          file,
          hostPageUrl: wopiHostPageUrl(file.id, result.editor.accessToken),
        }
      })
    } catch {
      setOffice((current) => {
        if (current.phase === 'closed') {
          return current
        }
        if (current.file.id !== file.id) {
          return current
        }
        return {phase: 'failed', file, message: '无法打开编辑器。'}
      })
    }
  }

  const closeOffice = () => {
    setOffice({phase: 'closed'})
    if (folderId) void loadFiles(folderId, kindRef.current)
    void loadShared()
  }

  const uploadPanel = (
    <VStack gap={3}>
      <Heading level={2}>上传</Heading>
      <FileInput
        label="选择文件"
        placeholder="选择一个或多个文件"
        description="点击上传会上传每一个已选文件。"
        isMultiple
        value={selected}
        onChange={(next) => {
          setSelected(next)
          setError('')
        }}
      />
      <Button label="上传" variant="primary" isLoading={isUploading} onClick={() => void upload()} />
    </VStack>
  )

  const emptyCopy = kind === 'all' ? '这个文件夹还没有文件。' : '这里还没有这一类文件。'
  const canControl = role === 'owner' || role === 'admin'

  const fileRows = (rows: DiskFile[], parentFolderId: string) =>
    rows.map((file) => (
      <FileRow
        key={file.id}
        file={file}
        isSelected={file.id === selectedFileId}
        onSelect={() => setSelectedFileId(file.id)}
        onDownload={(item) => void download(item)}
        onEdit={(item) => void openOffice(item)}
        onPreview={setPreview}
        onArchive={(item) => setArchive({file: item, folderId: parentFolderId})}
        onShare={(item) => {
          setShareItemId(item.id)
          setMode('share')
        }}
        onVersions={onOpenVersions}
        onDelete={(item) => void remove(item)}
      />
    ))

  return (
    <>
      <Layout
        height="fill"
        contentWidth={1000}
        defaultHasDividers
        header={
          <LayoutHeader hasDivider padding={4}>
            <VStack gap={3}>
              <HStack gap={4} vAlign="center" wrap="wrap">
                <StackItem size="fill">
                  <VStack gap={1}>
                    <Heading level={1}>我的文件</Heading>
                    <Text type="body" color="secondary">
                      {username ? `当前用户 ${username}` : '正在读取账号'}
                    </Text>
                  </VStack>
                </StackItem>
                <Button label="回收站" onClick={onOpenTrash} />
                <Button label="操作记录" onClick={onOpenLogs} />
                <Button label="退出" onClick={onLogout} />
              </HStack>
              <SectionTabs value={section} onChange={onSection} />
              <TabList
                role="tablist"
                hasDivider
                value={mode}
                onChange={(value) => {
                  if (value === 'files' || value === 'share' || value === 'open' || value === 'dashboard') {
                    setMode(value)
                  }
                }}
              >
                <Tab value="files" label="文件" panelId={MODE_PANEL_ID} />
                <Tab value="share" label="分享" panelId={MODE_PANEL_ID} />
                <Tab value="open" label="打开" panelId={MODE_PANEL_ID} />
                <Tab value="dashboard" label="统计" panelId={MODE_PANEL_ID} />
              </TabList>
            </VStack>
          </LayoutHeader>
        }
        content={
          <LayoutContent role="main">
            <VStack id={MODE_PANEL_ID} role="tabpanel" gap={4}>
              {error ? <Banner status="error" title={error} container="section" /> : null}
              {mode === 'share' ? (
                <ShareView token={token} presetItemId={shareItemId} onLogout={onLogout} />
              ) : mode === 'open' ? (
                <OpenShareView token={token} onLogout={onLogout} />
              ) : mode === 'dashboard' ? (
                <DashboardView token={token} onLogout={onLogout} />
              ) : office.phase !== 'closed' ? (
                <EditorSurface session={office} onClose={closeOffice} />
              ) : (
                <VStack gap={4}>
                  <TabList
                    role="tablist"
                    hasDivider
                    value={kind}
                    onChange={(value) => {
                      if (isBrowseKind(value)) {
                        setArchive(null)
                        setKind(value)
                      }
                    }}
                  >
                    {FILE_TABS.map((tab) => (
                      <Tab key={tab.kind} value={tab.kind} label={tab.label} panelId={FILE_PANEL_ID} />
                    ))}
                  </TabList>
                  <VStack id={FILE_PANEL_ID} role="tabpanel" gap={4}>
                    {archive && folderId ? (
                      <ArchivePanel
                        token={token}
                        file={archive.file}
                        folderId={archive.folderId}
                        onBack={() => setArchive(null)}
                        onLogout={onLogout}
                        onExtracted={() => {
                          if (archive.folderId === folderId) {
                            void loadFiles(folderId, kindRef.current)
                            return
                          }
                          void loadShared()
                        }}
                      />
                    ) : files.length === 0 ? (
                      <Text type="body">{emptyCopy}</Text>
                    ) : (
                      <List hasDividers>{fileRows(files, folderId ?? '')}</List>
                    )}
                  </VStack>
                  {shared.map((item) => (
                    <VStack key={item.drive.id} gap={2}>
                      <Heading level={2}>{item.drive.name}</Heading>
                      {item.files.length === 0 ? (
                        <Text type="body">这个共享盘还没有文件。</Text>
                      ) : (
                        <List hasDividers>{fileRows(item.files, item.drive.rootFolderId)}</List>
                      )}
                    </VStack>
                  ))}
                  {canControl ? (
                    <TransferControls
                      token={token}
                      fileId={selectedFileId}
                      fileName={
                        files.find((file) => file.id === selectedFileId)?.name ??
                        shared
                          .flatMap((item) => item.files)
                          .find((file) => file.id === selectedFileId)?.name ??
                        null
                      }
                      onLogout={onLogout}
                      onError={setError}
                    />
                  ) : null}
                  {isNarrow ? uploadPanel : null}
                </VStack>
              )}
            </VStack>
          </LayoutContent>
        }
        end={
          mode !== 'files' || isNarrow || office.phase !== 'closed' ? undefined : (
            <LayoutPanel width={320} padding={4} role="complementary">
              {uploadPanel}
            </LayoutPanel>
          )
        }
      />
      {preview ? <PreviewPane token={token} file={preview} onClose={() => setPreview(null)} /> : null}
    </>
  )
}
