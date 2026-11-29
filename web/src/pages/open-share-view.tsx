import {useState} from 'react'
import {VStack} from '@astryxdesign/core/Layout'
import {Text, Heading} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {TextInput} from '@astryxdesign/core/TextInput'
import {List, ListItem} from '@astryxdesign/core/List'
import {
  openShare,
  openShareContent,
  saveShare,
  shareMessage,
  type ShareChild,
  type SharePreview,
} from '../session'

export default function OpenShareView({
  token,
  onLogout,
}: {
  token: string
  onLogout: () => void
}) {
  const [shareId, setShareId] = useState('')
  const [code, setCode] = useState('')
  const [preview, setPreview] = useState<SharePreview | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [isOpening, setIsOpening] = useState(false)

  const open = async () => {
    setError('')
    setNotice('')
    setPreview(null)
    if (!shareId) {
      setError('填写分享编号。')
      return
    }
    setIsOpening(true)
    try {
      const result = await openShare(token, shareId, code)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (!result.ok) {
        setError(shareMessage(result.errorType, result.status))
        return
      }
      setPreview(result.preview)
    } catch {
      setError('请求没有完成。')
    } finally {
      setIsOpening(false)
    }
  }

  const download = async (child: ShareChild | null) => {
    setError('')
    setNotice('')
    const name = child?.name || preview?.name || 'download'
    const result = await openShareContent(token, shareId, code, child?.id ?? null, name)
    if (result.status === 401) {
      onLogout()
      return
    }
    if (!result.ok) {
      setError(shareMessage(result.errorType, result.status))
    }
  }

  const save = async (child: ShareChild | null) => {
    setError('')
    setNotice('')
    const result = await saveShare(token, shareId, code, child?.id ?? null)
    if (result.status === 401) {
      onLogout()
      return
    }
    if (!result.ok) {
      setError(shareMessage(result.errorType, result.status))
      return
    }
    setNotice(`已保存 ${result.name}`)
  }

  return (
    <VStack gap={4}>
      <Heading level={2}>打开分享</Heading>
      <Text type="body" color="secondary">
        打开、下载和保存都交给服务端判断。
      </Text>
      {error ? <Banner status="error" title={error} container="section" /> : null}
      {notice ? <Banner status="success" title={notice} container="section" /> : null}
      <TextInput label="分享编号" value={shareId} onChange={setShareId} autoComplete="off" />
      <TextInput label="提取码" value={code} onChange={setCode} type="password" autoComplete="off" />
      <Button label="打开" variant="primary" isLoading={isOpening} onClick={() => void open()} />
      {preview ? <PreviewBody preview={preview} onDownload={download} onSave={save} /> : null}
    </VStack>
  )
}

function PreviewBody({
  preview,
  onDownload,
  onSave,
}: {
  preview: SharePreview
  onDownload: (child: ShareChild | null) => void
  onSave: (child: ShareChild | null) => void
}) {
  const kind = preview.item_kind === 'folder' ? '文件夹' : '文件'
  const expiry = preview.expires_at ? `到期 ${preview.expires_at}` : '没有到期时间'
  return (
    <VStack gap={3}>
      <Heading level={3}>{preview.name || kind}</Heading>
      <Text type="body" color="secondary">
        {kind}
        {preview.size != null ? ` · ${preview.size} 字节` : ''} · {expiry}
      </Text>
      {preview.item_kind === 'folder' ? (
        preview.children.length === 0 ? (
          <Text type="body">这个文件夹里没有文件。</Text>
        ) : (
          <List hasDividers>
            {preview.children.map((child) => (
              <ListItem
                key={child.id}
                label={child.name}
                description={`${child.size} 字节`}
                endContent={
                  <VStack gap={2}>
                    <Button label="下载" onClick={() => void onDownload(child)} />
                    <Button label="保存" onClick={() => void onSave(child)} />
                  </VStack>
                }
              />
            ))}
          </List>
        )
      ) : (
        <VStack gap={2}>
          <Button label="下载" variant="primary" onClick={() => void onDownload(null)} />
          <Button label="保存到我的文件夹" onClick={() => void onSave(null)} />
        </VStack>
      )}
    </VStack>
  )
}
