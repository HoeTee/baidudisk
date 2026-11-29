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
import {browseKindForCategory, browseKindLabel, type BrowseKind, type DiskFile} from '../browse'
import {currentUsername, downloadFile, filesByKind, personalFolder, uploadFiles} from '../session'
import ArchivePanel from './archive-panel'
import PreviewPane from './preview-pane'
import SectionTabs, {type Section} from './section-tabs'

const FILE_PANEL_ID = 'file-kind-panel'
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

export default function DetailPage({
  token,
  onLogout,
  section,
  onSection,
}: {
  token: string
  onLogout: () => void
  section: Section
  onSection: (value: Section) => void
}) {
  const isNarrow = useMediaQuery('(max-width: 1024px)', true)
  const [username, setUsername] = useState('')
  const [folderId, setFolderId] = useState<string | null>(null)
  const [kind, setKind] = useState<BrowseKind>('all')
  const [files, setFiles] = useState<DiskFile[]>([])
  const [selected, setSelected] = useState<File | File[] | null>(null)
  const [error, setError] = useState('')
  const [isUploading, setIsUploading] = useState(false)
  const [archive, setArchive] = useState<DiskFile | null>(null)
  const [preview, setPreview] = useState<DiskFile | null>(null)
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

  useEffect(() => {
    let active = true
    const readAccount = async () => {
      const me = await currentUsername(token)
      if (!active) return
      if (me.status === 401) {
        onLogout()
        return
      }
      setUsername(me.username ?? '')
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
      setFolderId(folder.folder.id)
    }
    void readAccount()
    return () => {
      active = false
    }
  }, [onLogout, token])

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

  const isArchiveName = (name: string) => {
    const lower = name.toLowerCase()
    return lower.endsWith('.zip') || lower.endsWith('.rar')
  }

  const download = async (file: DiskFile) => {
    setError('')
    const result = await downloadFile(token, file)
    if (!result.ok) {
      setError('下载被拒绝，响应不是文件内容。')
    }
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
        onChange={setSelected}
      />
      <Button label="上传" variant="primary" isLoading={isUploading} onClick={() => void upload()} />
    </VStack>
  )

  const emptyCopy = kind === 'all' ? '这个文件夹还没有文件。' : '这里还没有这一类文件。'

  return (
    <>
    <Layout
      height="fill"
      contentWidth={1000}
      defaultHasDividers
      header={
        <LayoutHeader hasDivider padding={4}>
          <VStack gap={3}>
            <HStack gap={4} vAlign="center">
              <StackItem size="fill">
                <VStack gap={1}>
                  <Heading level={1}>我的文件</Heading>
                  <Text type="body" color="secondary">
                    {username ? `当前用户 ${username}` : '正在读取账号'}
                  </Text>
                </VStack>
              </StackItem>
              <Button label="退出" onClick={onLogout} />
            </HStack>
            <SectionTabs value={section} onChange={onSection} />
          </VStack>
        </LayoutHeader>
      }
      content={
        <LayoutContent role="main">
          <VStack gap={4}>
            {error ? <Banner status="error" title={error} container="section" /> : null}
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
                  file={archive}
                  folderId={folderId}
                  onBack={() => setArchive(null)}
                  onLogout={onLogout}
                  onExtracted={() => void loadFiles(folderId, kindRef.current)}
                />
              ) : files.length === 0 ? (
                <Text type="body">{emptyCopy}</Text>
              ) : (
                <List hasDividers>
                  {files.map((file) => (
                    <ListItem
                      key={file.id}
                      label={file.name}
                      description={`${file.size} 字节，${browseKindLabel(browseKindForCategory(file.category))}`}
                      endContent={
                        <HStack gap={2}>
                          {isArchiveName(file.name) ? (
                            <Button label="查看内容" size="sm" onClick={() => setArchive(file)} />
                          ) : null}
                          <Button
                            label="预览"
                            size="sm"
                            data-preview-file={file.name}
                            onClick={() => setPreview(file)}
                          />
                          <Button label="下载" size="sm" onClick={() => void download(file)} />
                        </HStack>
                      }
                    />
                  ))}
                </List>
              )}
            </VStack>
            {isNarrow ? uploadPanel : null}
          </VStack>
        </LayoutContent>
      }
      end={
        isNarrow ? undefined : (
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
