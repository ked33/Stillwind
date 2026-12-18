package io.github.ked33.stillwind;

import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;

/** Loaded from the instrumentation APK by app_process under the shell UID. */
public final class StillwindNetworkProbe {
    public static void main(String[] args) {
        try {
            if(args.length!=1 || !"https://example.com".equals(args[0])) throw new IllegalArgumentException("Fixed synthetic target required");
            HttpURLConnection request=(HttpURLConnection)new URL(args[0]).openConnection();
            request.setConnectTimeout(15000);request.setReadTimeout(15000);
            request.setRequestProperty("User-Agent","Stillwind-smoke-probe");
            int status=request.getResponseCode();
            ByteArrayOutputStream body=new ByteArrayOutputStream();
            try(InputStream input=request.getInputStream()) {
                byte[] buffer=new byte[4096];int count;
                while((count=input.read(buffer))>=0){if(body.size()+count>1024*1024)throw new IllegalStateException("Response too large");body.write(buffer,0,count);}
            } finally {request.disconnect();}
            boolean passed=status==200 && new String(body.toByteArray(),StandardCharsets.UTF_8).contains("Example Domain");
            System.out.println("{\"passed\":"+passed+",\"status\":"+status+",\"bytes\":"+body.size()+"}");
            if(!passed)System.exit(1);
        } catch(Exception failure) {
            System.out.println("{\"passed\":false,\"error\":\""+failure.getClass().getSimpleName()+"\"}");
            System.exit(1);
        }
    }
}
