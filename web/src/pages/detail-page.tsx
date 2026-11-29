import {useCallback, useEffect, useState} from 'react'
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
import {
  currentUsername,
  downloadFile,
  listFiles,
  personalFolder,
  uploadFile,
  type DiskFile,
} from '../session'
import ArchivePanel from './archive-panel'
import PreviewPane from './preview-pane'
import SectionTabs, {type Section} from './section-tabs'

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
  const [files, setFiles] = useState<DiskFile[]>([])
  const [selected, setSelected] = useState<File | null>(null)
  const [error, setError] = useState('')
  const [isUploading, setIsUploading] = useState(false)
  const [archive, setArchive] = useState<DiskFile | null>(null)
  const [preview, setPreview] = useState<DiskFile | null>(null)

  const load = useCallback(async () => {
    const me = await currentUsername(token)
    if (me.status === 401) {
      onLogout()
      return
    }
    setUsername(me.username ?? '')
    const folder = await personalFolder(token)
    if (!folder.folder) {
      setError('没有找到个人文件夹。')
      return
    }
    setFolderId(folder.folder.id)
    const listed = await listFiles(token, folder.folder.id)
    if (listed.status === 401) {
      onLogout()
      return
    }
    if (listed.status !== 200) {
      setError('读取文件列表失败。')
      return
    }
    setFiles(listed.files)
  }, [onLogout, token])

  useEffect(() => {
    void load()
  }, [load])

  useEffect(() => {
    return () => {
      document.querySelectorAll('[data-astryx-live-region]').forEach((node) => node.remove())
    }
  }, [])

  const upload = async () => {
    if (!folderId || !selected) {
      setError('先选择一个文件。')
      return
    }
    setError('')
    setIsUploading(true)
    try {
      const result = await uploadFile(token, folderId, selected)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status === 507) {
        setError('已超过配额。1 G = 1 GiB = 1,073,741,824 字节。')
        return
      }
      if (result.status !== 201) {
        setError('上传没有完成。')
        return
      }
      setSelected(null)
      await load()
    } catch {
      setError('上传没有完成。')
    } finally {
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
        placeholder="选择一个文件"
        value={selected}
        onChange={(next) => setSelected(next instanceof File ? next : null)}
      />
      <Button label="上传" variant="primary" isLoading={isUploading} onClick={upload} />
    </VStack>
  )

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
            {archive && folderId ? (
              <ArchivePanel
                token={token}
                file={archive}
                folderId={folderId}
                onBack={() => setArchive(null)}
                onLogout={onLogout}
                onExtracted={() => void load()}
              />
            ) : files.length === 0 ? (
              <Text type="body">这个文件夹还没有文件。</Text>
            ) : (
              <List hasDividers>
                {files.map((file) => (
                  <ListItem
                    key={file.id}
                    label={file.name}
                    description={`${file.size} 字节`}
                    endContent={
                      <HStack gap={2}>
                        {isArchiveName(file.name) ? (
                          <Button label="查看内容" size="sm" onClick={() => setArchive(file)} />
                        ) : null}
                        <Button label="预览" size="sm" data-preview-file={file.name} onClick={() => setPreview(file)} />
                        <Button label="下载" size="sm" onClick={() => void download(file)} />
                      </HStack>
                    }
                  />
                ))}
              </List>
            )}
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
